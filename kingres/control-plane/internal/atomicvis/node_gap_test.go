// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// markNotReady is what the extension does by itself on an update or a downgrade of the extension, on a restore, on a reset and on a node that was added:
// the group row of the node's database is not ready, with a note. The cluster is not told.
func (r *rig) markNotReady(node int32, note string) {
	r.t.Helper()
	if !r.fake.With(node, func(n *FakeNode) {
		d := n.db(testDB)
		d.GroupReady, d.Note = false, note
	}) {
		r.t.Fatalf("no node %d", node)
	}
}

// A group that the extension marked not ready while the cluster is ready becomes a gap of the cluster after the second pass that sees it, and the keeper
// restores it after Wt like any other gap.
func TestAGroupThatANodeMarkedNotReadyBecomesAGap(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.tick() // remembers the primaries
	r.markNotReady(3, "extension changed")
	r.tick() // the first sighting only remembers
	if st := r.state(testDB); !st.ClusterReady || st.GapGen != 0 {
		t.Fatalf("a single sighting entered a gap: %+v", st)
	}
	r.tick() // the second sighting enters the gap
	st := r.state(testDB)
	if st.ClusterReady || st.GapGen != 1 || !strings.Contains(st.GapReason, "group 1 at node 3") || !strings.Contains(st.GapReason, "extension changed") {
		t.Fatalf("the gap was not entered: %+v", st)
	}
	r.fake.All(func(n *FakeNode) {
		if n.Node.Primary && n.db(testDB).ClusterReady {
			t.Errorf("node %d was not told that the cluster is not ready", n.Node.ID)
		}
	})
	if got := r.auditActions(); !slices.Contains(got, AuditNotReady) {
		t.Errorf("no not-ready event was written: %v", got)
	}
	r.pass(2 * time.Second)
	r.tick()
	if r.state(testDB).ClusterReady {
		t.Fatal("restored before Wt")
	}
	r.pass(3 * time.Second)
	r.tick()
	if st := r.state(testDB); !st.ClusterReady || st.GapGen != 1 {
		t.Fatalf("not restored: %+v", st)
	}
	r.fake.With(3, func(n *FakeNode) {
		if !n.db(testDB).GroupReady {
			t.Error("the group was not marked ready again")
		}
	})
}

// A group that is not ready for one pass only (the clearing of a promotion that was proved complete) is no gap.
func TestAGroupThatIsReadyAgainAfterOnePassIsNoGap(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.tick()
	r.markNotReady(1, "promoted")
	r.tick()
	r.fake.With(1, func(n *FakeNode) { n.db(testDB).GroupReady, n.db(testDB).Note = true, "" })
	r.tick()
	r.markNotReady(1, "promoted")
	r.tick() // a new first sighting: the earlier one was forgotten when the group was ready
	if st := r.state(testDB); !st.ClusterReady || st.GapGen != 0 {
		t.Fatalf("%+v", st)
	}
}

// A database that no node records, and a cluster that is already not ready, are left alone (no second gap number for the same cause).
func TestNodeGapsAreNotEnteredTwice(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeEnforce, time.Hour)
	r.tick()
	r.markNotReady(5, "restored")
	r.tick()
	r.tick()
	if st := r.state(testDB); st.GapGen != 1 {
		t.Fatalf("%+v", st)
	}
	r.tick()
	r.tick()
	if st := r.state(testDB); st.GapGen != 1 {
		t.Fatalf("the same cause entered another gap: %+v", st)
	}
}

// While a mode task runs the keeper leaves the database to the task.
func TestNodeGapsWaitForARunningTask(t *testing.T) {
	r := newRig(t)
	r.steady(testDB, ModeObserve, time.Hour)
	r.tick()
	r.mu.Lock()
	r.running[testDB] = 9
	r.mu.Unlock()
	r.markNotReady(3, "reset")
	r.tick()
	r.tick()
	r.tick()
	if st := r.state(testDB); !st.ClusterReady || st.GapGen != 0 {
		t.Fatalf("the keeper entered a gap under a running task: %+v", st)
	}
}
