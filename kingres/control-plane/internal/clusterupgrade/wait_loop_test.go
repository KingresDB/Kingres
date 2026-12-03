// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The wait steps of the run do not hold the polling loop of the engine. A task that only the poll can claim (the failover of a group whose server the run waits for, orphaned when
// the kingresd that ran it was restarted) must be claimed while the run waits; a wait that sleeps inside the step would hold the one loop of the engine, and the run would wait
// for a server that comes back only when that task has run (found by the cluster test of a failover of group 0 at the leader's own install).
func TestTheWaitOfTheRunDoesNotHoldTheLoopOfTheEngine(t *testing.T) {
	f := newFake()
	notYet := Health{Reachable: true, InstancesRunning: true, VersionIsTarget: true, StandbysInSync: false, LeasesHeld: true, Detail: "the old primary of group 0 is not back"}
	f.health["10.0.0.1"] = []Health{ready(), notYet} // ready before the install, then not back
	in := Input{Version: "0.3.0", Servers: servers3(), SysdbVersion: 61}
	clk := newFClock()
	engClk := newFClock()
	st := task.NewMemStoreClock(engClk.Now)
	ran := false
	other := task.Definition{Kind: "orphan.failover", Steps: []task.Step{{Name: "Finish", Run: func(context.Context, *task.Env) error { ran = true; return nil }}}}
	def := Definition(Deps{Cluster: f, Clock: clk.Clock(), Timing: DefaultTiming()})
	eng, err := task.NewEngine(st, []task.Definition{def, other}, task.Options{Holder: "A", Lease: 30 * time.Second, Now: engClk.Now, StoreTries: 1, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	up, err := eng.Submit(ctx, Kind, task.Subject{Type: SubjectType, ID: SubjectID}, in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	// one run of the loop: it goes on to the wait for the first server and returns there, with the run unfinished
	if _, err := eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := eng.Get(ctx, up.ID)
	if got.State != task.Running && got.State != task.Pending || !strings.Contains(got.Detail, "waiting for server 10.0.0.1") {
		t.Fatalf("the run is %s %q: the wait did not end the step for one poll", got.State, got.Detail)
	}
	// the other task is submitted while the run waits, and the loop claims it before it comes back to the run
	if _, err := eng.Submit(ctx, "orphan.failover", task.Subject{Type: "server", ID: "10.0.0.2"}, struct{}{}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the task that only the poll can claim did not run while the run waited")
	}
}
