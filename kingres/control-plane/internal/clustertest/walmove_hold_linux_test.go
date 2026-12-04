// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// W-G1 and W-S1 of phase 20 on a real cluster: the guards of an instance under a move, and the subject of the move, while the move stands still.
//
// The victim server hosts only standbys (its primary was handed away first). A move that stands still is made with the fault file of the victim:
// walMoveHoldPoint holds the state machine at a point (the instance is stopped and the state file says where), walMoveExitPoint ends kingresd there
// (the leader then pauses the task). The groups are told apart by where their standby is: a group with a standby on the victim has an instance on the
// move's server, the other group has none.

type wmGroups struct {
	onVictim, elsewhere int // a group with its standby on the victim server, and one with its standby on another server
	primary             map[int]string
}

func (m wmEnv) groups(t *testing.T) wmGroups {
	t.Helper()
	prim, _ := primaryOf(t, m.leader)
	g := wmGroups{onVictim: -1, elsewhere: -1, primary: prim}
	for id, sbs := range topology(t, m.leader) {
		if len(sbs) != 1 {
			continue
		}
		if sbs[0].server == m.old.Host {
			if g.onVictim < 0 || g.onVictim == 0 {
				g.onVictim = id
			}
		} else if g.elsewhere < 0 || g.elsewhere == 0 {
			g.elsewhere = id
		}
	}
	if g.onVictim < 0 || g.elsewhere < 0 {
		t.Fatalf("the groups cannot be told apart: %+v", g)
	}
	return g
}

func (m wmEnv) failover(t *testing.T, g wmGroups, group int) (int, map[string]any) {
	t.Helper()
	return m.leader.Do("POST", "/servers/"+g.primary[group]+"/failover", map[string]any{"mode": "graceful", "shardGroupIds": []int{group}}, nil)
}

// waitPhase waits until the move on the victim is at the phase (the state file says so before the action of the phase).
func (m wmEnv) waitPhase(t *testing.T, phase string) map[string]any {
	t.Helper()
	var mv map[string]any
	until(t, 3*time.Minute, "the move on the victim to be at the phase "+phase, func() bool {
		mv, _ = m.dirState(t)["move"].(map[string]any)
		return mv != nil && mv["phase"] == phase
	})
	return mv
}

// W-G1: a move that stands still before its point of no return. The stopped instance is not started by request; a failover of a group that has an
// instance on the server is refused; the failover of a group that has none is not (it runs to its end beside the move); and when the move is let go it
// ends.
func TestWalMoveHeldMoveGuardsItsInstanceAndItsGroups(t *testing.T) {
	m := wmCluster(t, "")
	g := m.groups(t)
	// the first instance (the own instance of the server, 1) is moved and runs; the second one holds at its copy, stopped, so that the role of a session on
	// the server can still be checked (instance 1 answers it)
	m.old.SetFaults(fault.Spec{WalMoveHoldPoint: "before:copying", WalMoveHoldSkip: 1})
	id, st, resp := m.startMove(t)
	if id == nil {
		t.Fatalf("moveWalDirectory: %d %v", st, resp)
	}
	var mv map[string]any
	until(t, 5*time.Minute, "the second instance to be held at its copy", func() bool {
		st, d := m.leader.Do("GET", "/servers/"+m.old.Host+"/wal-directory", nil, nil)
		if st != 200 {
			t.Logf("getWalDirectory while the move is held: %d %v", st, d["code"])
			return false
		}
		mv, _ = d["move"].(map[string]any)
		return mv != nil && mv["phase"] == "copying" && int(mv["instanceId"].(float64)) != 1
	})
	t.Logf("the move is held at copying on instance %v; group %d has its standby on the victim, group %d has not", mv["instanceId"], g.onVictim, g.elsewhere)
	// (The operations by request of the server name a primary by its catalog id; a standby instance is not one of them, so the guard of a standby by
	// request has no route to be tried here. It is covered by the instance tests and by the failover refusals below.)

	// a group with an instance on the move's server
	st, out := m.failover(t, g, g.onVictim)
	t.Logf("failover of group %d (standby on the victim) beside the running move: %d %v", g.onVictim, st, out)
	if st != 409 {
		t.Errorf("the failover of a group that has an instance on the server of a running move answered %d %v, want 409", st, out)
	}
	// a group with none
	st, out = m.failover(t, g, g.elsewhere)
	if st != 202 {
		t.Fatalf("the failover of group %d, which has no instance on the server of the move: %d %v", g.elsewhere, st, out)
	}
	if b := foWaitTask(t, m.leader, clustertest.TaskID(out), 8*time.Minute, "done", "failed"); b["state"] != "done" {
		t.Errorf("the failover beside the move ended %v: %v", b["state"], b["error"])
	}
	if st, d := m.leader.Do("GET", "/servers/"+m.old.Host+"/wal-directory", nil, nil); st != 200 || d["move"] == nil {
		t.Logf("getWalDirectory beside the held move: %d move=%v code=%v", st, d["move"], d["code"])
	}

	m.old.Heal()
	if body := m.settle(t, id, 20*time.Minute); body["state"] != "done" {
		t.Fatalf("the move ended %v after it was let go: %v\n%s", body["state"], body["error"], m.walLog())
	}
	m.allMoved(t)
	m.healthy(t)
	m.finish(t)
}

// W-S1: the subject of the move. kingresd of the server ends during the move (the instance stays stopped, the leader pauses the task): a paused move
// refuses no failover, so the failover of a group with an instance on that server is not refused by the move (it may be refused for another reason, its
// standby is down), and the failover of another group runs to its end; when the server is back the move is rolled back by the local recovery and the
// whole move works.
func TestWalMovePausedMoveRefusesNoFailover(t *testing.T) {
	m := wmCluster(t, "")
	g := m.groups(t)
	m.old.SetFaults(fault.Spec{WalMoveExitPoint: "before:copying"})
	id, st, resp := m.startMove(t)
	if id == nil {
		t.Fatalf("moveWalDirectory: %d %v", st, resp)
	}
	if !m.old.WaitExit(4 * time.Minute) {
		t.Fatalf("kingresd of the victim did not end:\n%s", m.walLog())
	}
	body := foWaitTask(t, m.leader, id, 5*time.Minute, "paused", "failed")
	t.Logf("the task after kingresd of the victim ended: %v %v", body["state"], body["error"])
	if body["state"] != "paused" {
		t.Fatalf("the task is %v, want paused", body["state"])
	}
	st, out := m.failover(t, g, g.onVictim)
	t.Logf("failover of group %d (standby on the dead victim) beside the paused move: %d %v", g.onVictim, st, out)
	if st == 409 && out["code"] == wmExclusionCode {
		t.Errorf("a paused move refused a failover: %d %v", st, out)
	}
	st, out = m.failover(t, g, g.elsewhere)
	if st != 202 {
		t.Fatalf("the failover of group %d beside the paused move: %d %v", g.elsewhere, st, out)
	}
	if b := foWaitTask(t, m.leader, clustertest.TaskID(out), 8*time.Minute, "done", "failed"); b["state"] != "done" {
		t.Errorf("the failover beside the paused move ended %v: %v", b["state"], b["error"])
	}

	m.old.Heal()
	m.old.Start()
	nid := m.advance(t, id)
	body = m.settle(t, nid, 20*time.Minute)
	t.Logf("the task after the victim came back: %v %v", body["state"], body["error"])
	m.complete(t)
	m.finish(t)
}

// wmExclusionCode is the code that a failover refused by a running move answers (read from the answer of the held move).
const wmExclusionCode = "operation_in_progress"
