// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

type fakeFeed struct {
	mu    sync.Mutex
	snap  Snapshot
	err   error
	audit []AuditItem
	phase string
}

func (f *fakeFeed) Snapshot(context.Context) (Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap, f.err
}
func (f *fakeFeed) Audit(context.Context) ([]AuditItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.audit, nil
}
func (f *fakeFeed) MovePhase(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.phase, nil
}

// threeGroups is a healthy cluster of three servers: groups 0..2 (group 0 is the map group) with their primaries on nodes 0..2, one standby each.
func threeGroups() Snapshot {
	s := Snapshot{Reachable: 3, Total: 3, Durability: "sync", Leader: 0, Claims: map[int][]int{}}
	for i := 0; i < 3; i++ {
		id := i
		s.Groups = append(s.Groups, GroupView{ID: id, IsMap: i == 0, Term: 5, SyncNames: "ANY 1 (s)",
			Primary:  &Member{InstanceID: 1, Node: i, Running: true},
			Standbys: []Member{{InstanceID: 100 + i, Node: (i + 1) % 3, Running: true, Streaming: true}}})
		s.Claims[id] = []int{i}
	}
	return s
}

func newEnv(f *fakeFeed) *Env {
	return NewEnv(f, EnvConfig{Start: time.Now(), ExpectStandbys: 1, TriggerWait: 300 * time.Millisecond})
}

func TestStableAndObservation(t *testing.T) {
	f := &fakeFeed{snap: threeGroups()}
	e := newEnv(f)
	if e.Observe().Stable {
		t.Fatal("nothing was read yet: not stable")
	}
	e.Poll(context.Background())
	o := e.Observe()
	if !o.Stable || !o.MajorityReachable || o.Durability != "sync" || len(o.Groups) != 3 || o.Groups[1].Primary != "node-1" || o.Groups[0].StreamingSync != 1 {
		t.Fatalf("observation %+v", o)
	}
	// a second claim of the primary of group 2 (a split brain) is not stable and is in the topology
	f.snap.Claims[2] = []int{1, 2}
	e.Poll(context.Background())
	if e.Observe().Stable {
		t.Fatal("two claims: not stable")
	}
	// a standby that does not stream
	f.snap = threeGroups()
	f.snap.Groups[1].Standbys[0].Streaming = false
	e.Poll(context.Background())
	if e.Observe().Stable || e.Observe().Groups[1].StreamingSync != 0 {
		t.Fatal("a standby that does not stream: not stable")
	}
	// an unreadable cluster
	f.err = errors.New("no node answers")
	e.Poll(context.Background())
	if o := e.Observe(); o.Stable || o.MajorityReachable {
		t.Fatalf("unreadable: %+v", o)
	}
	if len(e.Errors()) != 1 {
		t.Fatalf("errors %v", e.Errors())
	}
}

func TestTopologyRecordsAreWhatC1Reads(t *testing.T) {
	f := &fakeFeed{snap: threeGroups()}
	e := newEnv(f)
	e.Poll(context.Background())
	f.snap.Claims[2] = []int{1, 2}
	e.cfg.PollMs = 1
	e.lastTop = -10000 // force a record
	e.Poll(context.Background())
	h := &chaos.History{Obs: e.Topology()}
	h.Ops = []chaos.Record{{Rec: chaos.RecOp, ID: 1, Workload: chaos.WMono, Op: "write", Key: "k", Value: 1, InvokeNs: 1, CompleteNs: 2, Type: chaos.OK}}
	res, err := chaos.Check(h, chaos.Config{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, k := range res.Kinds() {
		found = found || k[:2] == "C1"
	}
	if !found {
		t.Fatalf("two claims at once must be a C1 violation, got %v", res.Kinds())
	}
}

func TestResolve(t *testing.T) {
	f := &fakeFeed{snap: threeGroups()}
	e := newEnv(f)
	if _, err := e.Resolve(chaos.SelPrimaryOfGroup, 0); err == nil {
		t.Fatal("before the first reading nothing resolves")
	}
	e.Poll(context.Background())
	for _, c := range []struct {
		sel   chaos.Selector
		group int
		name  string
		info  string
	}{
		{chaos.SelPrimaryOfGroup, 1, "node-1", "instance=1"},
		{chaos.SelServerOfGroupPrimary, 2, "node-2", ""},
		{chaos.SelSyncStandbyOfGroup, 0, "node-1", "instance=100"},
		{chaos.SelMapGroupPrimary, 0, "node-0", "instance=1"},
		{chaos.SelManagerLeader, 0, "node-0", ""},
		{chaos.SelLink, 2, "node-2", ""},
	} {
		got, err := e.Resolve(c.sel, c.group)
		if err != nil || got.Name != c.name || got.Info != c.info {
			t.Errorf("%s g%d: %+v %v, want %s %q", c.sel, c.group, got, err, c.name, c.info)
		}
		if _, _, perr := ParseTarget(got, 3); perr != nil {
			t.Errorf("%s: the target does not parse: %v", c.sel, perr)
		}
	}
	if _, err := e.Resolve(chaos.SelPrimaryOfGroup, 7); err == nil {
		t.Error("a group that does not exist")
	}
	f.snap.Groups[0].Primary.Running = false
	e.Poll(context.Background())
	if _, err := e.Resolve(chaos.SelPrimaryOfGroup, 0); err == nil {
		t.Error("a primary that is down is not a target: the event is skipped")
	}
	f.snap.Groups[0].Standbys[0].Streaming = false
	e.Poll(context.Background())
	if _, err := e.Resolve(chaos.SelSyncStandbyOfGroup, 0); err == nil {
		t.Error("no streaming standby")
	}
}

func TestSignals(t *testing.T) {
	f := &fakeFeed{snap: threeGroups()}
	e := newEnv(f)
	at := func(ms int64) time.Time { return e.cfg.Start.Add(time.Duration(ms) * time.Millisecond) }
	f.audit = []AuditItem{
		{ID: 1, Action: "autoFailover", At: at(1000)},
		{ID: 2, Action: "leaseLost", At: at(2000), Resource: "1"},
		{ID: 3, Action: "login", At: at(1500)},
		{ID: 4, Action: "leaseFenced", At: at(9000), Resource: "0"},
	}
	e.Poll(context.Background())
	e.Poll(context.Background()) // an item is counted once
	got := e.Signals(0, 5000, 0)
	if len(got) != 1 || got[0] != chaos.SigAutoFailoverTask {
		t.Fatalf("group 0, window 0..5000: %v", got) // the lease loss names group 1
	}
	got = e.Signals(0, 5000, 1)
	if len(got) != 2 {
		t.Fatalf("group 1: %v", got)
	}
	if got := e.Signals(5000, 6000, 1); len(got) != 0 {
		t.Fatalf("outside the window: %v", got)
	}
	if m := chaos.LabelMechanism(e.Signals(0, 5000, 1)); m != chaos.MechAuto {
		t.Fatalf("mechanism %v", m)
	}
}

func TestRestartSignal(t *testing.T) {
	f := &fakeFeed{snap: threeGroups()}
	e := newEnv(f)
	e.Poll(context.Background())
	f.snap.Groups[0].Primary.Running = false
	e.Poll(context.Background())
	f.snap.Groups[0].Primary.Running = true
	e.Poll(context.Background())
	if got := e.Signals(0, 1<<40, 0); len(got) != 1 || got[0] != chaos.SigInstanceRestart {
		t.Fatalf("an instance that went down and came back is a restart: %v", got)
	}
}

func TestWaitTrigger(t *testing.T) {
	f := &fakeFeed{snap: threeGroups(), phase: "copying"}
	e := newEnv(f)
	tr := chaos.Trigger{Kind: "bucket_move_phase", Value: "switching"}
	go func() { time.Sleep(100 * time.Millisecond); f.mu.Lock(); f.phase = "switching"; f.mu.Unlock() }()
	if _, err := e.WaitTrigger(context.Background(), tr); err != nil || e.TriggerMisses() != 0 {
		t.Fatalf("the phase arrives: %v misses %d", err, e.TriggerMisses())
	}
	f.mu.Lock()
	f.phase = "copying"
	f.mu.Unlock()
	if _, err := e.WaitTrigger(context.Background(), tr); err != nil || e.TriggerMisses() != 1 {
		t.Fatalf("the phase never comes: fires anyway and counts a miss: %v %d", err, e.TriggerMisses())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.WaitTrigger(ctx, tr); err == nil {
		t.Fatal("a cancelled run stops the wait")
	}
	if _, err := e.WaitTrigger(context.Background(), chaos.Trigger{Kind: "failover_step", Value: "x"}); err == nil {
		t.Fatal("a trigger kind that this rig cannot see is refused")
	}
}

// The scheduler runs on this Env: a short schedule resolves, applies and heals through the adapter's nemeses.
func TestRunnerOnTheEnv(t *testing.T) {
	f := &fakeFeed{snap: threeGroups()}
	e := newEnv(f)
	e.Poll(context.Background())
	src := &fakeSrc{}
	nems := Nemeses(src, Config{Nodes: 3})
	s := &chaos.Schedule{Seed: 1, Tier: "tier0", DurationMs: 600, Groups: 3, Events: []chaos.Event{
		{ID: 1, AtMs: 50, Nemesis: chaos.N2, Selector: chaos.SelServerOfGroupPrimary, Group: 1, HealAfterMs: 200},
	}}
	rec, err := chaos.Run(context.Background(), s, nems, e, chaos.Options{StableTimeoutMs: 2000, PollMs: 50})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Applied != 1 || rec.Healed != 1 || len(src.log) != 2 || src.log[0] != "start kill-kingresd-1" {
		t.Fatalf("record %+v calls %v", rec, src.log)
	}
}

// a cluster that stays unstable is reported with the reason, once in 30 seconds
func TestUnstableIsReported(t *testing.T) {
	f := &fakeFeed{snap: threeGroups()}
	f.snap.Groups[2].Standbys[0].Streaming = false
	var got []string
	e := NewEnv(f, EnvConfig{Start: time.Now(), ExpectStandbys: 1, Report: func(s string) { got = append(got, s) }})
	e.Poll(context.Background())
	e.noteStable(40000, false, "x") // 40 s after the first reading
	e.noteStable(41000, false, "x")
	if len(got) != 1 || !strings.Contains(got[0], "not stable for") {
		t.Fatalf("reports %v", got)
	}
	e.Poll(context.Background())
	if e.unstable < 0 {
		t.Fatal("still unstable")
	}
	f.snap = threeGroups()
	e.Poll(context.Background())
	if e.unstable != -1 {
		t.Fatal("stable again")
	}
	_, why := e.observe(0, func() Snapshot { s := threeGroups(); s.Groups[2].Standbys[0].Streaming = false; return s }())
	if !strings.Contains(why, "group 2 (id 2)") || !strings.Contains(why, "0 streaming") {
		t.Fatalf("why %q", why)
	}
}
