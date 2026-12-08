// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// walFake is the WAL root of one server: the calls of the leader are answered by a small state machine per instance.
type walFake struct {
	mu        sync.Mutex
	checkOK   bool
	calls     []string
	state     map[int]string // prepared, running, ended-ok, failed, ended
	ended     map[int]string
	passed    map[int]bool
	runs      map[int]int
	onRun     func(id int) // a script for the instance that has just got its run call
	unreach   bool
	belowRoot map[int]bool
	markers   map[int]string // the answer of inspect: the marker of an instance whose WAL is below the root
	// stateReads counts the reads that came through WalState (no fence header).
	stateReads int
}

func newWalFake() *walFake {
	return &walFake{checkOK: true, state: map[int]string{}, ended: map[int]string{}, passed: map[int]bool{}, runs: map[int]int{}, belowRoot: map[int]bool{}}
}

func (f *walFake) WalCheck(_ context.Context, _ string, req wire.WalCheckRequest) (wire.WalCheckResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "check")
	if f.unreach {
		return wire.WalCheckResponse{}, errors.New("connection refused")
	}
	if !f.checkOK {
		return wire.WalCheckResponse{OK: false, Reasons: []wire.WalReason{{Code: walcheck.NotAMountPoint, Text: "Nothing is mounted at " + walcheck.Root}}}, nil
	}
	return wire.WalCheckResponse{OK: true, Mounted: true, MountSource: "/dev/x", FilesystemType: "ext4", FreeBytes: 1 << 40, NeededBytes: req.NeededBytes}, nil
}

func (f *walFake) WalPrepare(context.Context, string, wire.WalPrepareRequest) (wire.WalPrepareResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "prepare-root")
	return wire.WalPrepareResponse{WalCheckResponse: wire.WalCheckResponse{OK: true, MountSource: "/dev/x", FilesystemType: "ext4"}}, nil
}

func (f *walFake) WalState(ctx context.Context, server string, req wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	if req.Phase != wire.WalMoveInspect && req.Phase != wire.WalMoveStatus {
		return wire.WalMoveResponse{}, errors.New("not a read phase")
	}
	f.mu.Lock()
	f.stateReads++
	f.mu.Unlock()
	return f.WalMove(ctx, server, req)
}

func (f *walFake) WalMove(_ context.Context, _ string, req wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unreach {
		return wire.WalMoveResponse{}, errors.New("connection refused")
	}
	id := req.InstanceID
	f.calls = append(f.calls, fmt.Sprintf("%s:%d", req.Phase, id))
	resp := func(st string) wire.WalMoveResponse {
		return wire.WalMoveResponse{Phase: "copying", State: st, Ended: f.ended[id], Passed: f.passed[id]}
	}
	switch req.Phase {
	case wire.WalMovePrepare:
		if f.belowRoot[id] {
			return wire.WalMoveResponse{Phase: "done", State: "ended", Ended: "alreadyBelowRoot"}, nil
		}
		if f.state[id] == "" {
			f.state[id] = "prepared"
		}
		return resp("idle"), nil
	case wire.WalMoveRun:
		f.runs[id]++
		f.state[id] = "running"
		if f.onRun != nil {
			f.onRun(id)
		}
		return resp("running"), nil
	case wire.WalMoveStatus:
		switch f.state[id] {
		case "running":
			f.state[id] = "ended-ok" // the next poll sees the end
			return resp("running"), nil
		case "ended-ok":
			f.belowRoot[id] = true
			return wire.WalMoveResponse{Phase: "done", State: "idle"}, nil
		case "failed":
			return resp("failed"), nil
		case "ended":
			return resp("ended"), nil
		}
		return wire.WalMoveResponse{Phase: "done", State: "idle"}, nil
	case wire.WalMoveInspect:
		n := int64(64 << 20)
		return wire.WalMoveResponse{Phase: "inspect", State: "idle", Marker: f.markers[id], WalBytes: &n}, nil
	case wire.WalMoveProbe:
		return wire.WalMoveResponse{Phase: "probe", State: "idle", CopyRate: 64 << 20}, nil
	case wire.WalMoveRollback:
		f.state[id] = "ended"
		f.ended[id] = "rolledBackLocally"
		return resp("ended"), nil
	}
	return wire.WalMoveResponse{}, nil
}

type walTopo struct{ ins []extregistry.Instance }

func (t walTopo) Instances(context.Context) ([]extregistry.Instance, error) { return t.ins, nil }

type walRig struct {
	t    *testing.T
	o    *Ops
	eng  *task.Engine
	fake *walFake
	sys  *pgx.Conn
	list []PreloadInstance
	topo walTopo
}

func newWalRig(t *testing.T, list []PreloadInstance, topo []extregistry.Instance) *walRig {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE "+sysdb.Database); err != nil {
		t.Fatal(err)
	}
	sys := in.Connect(t, sysdb.Database)
	if _, err := sysdb.Migrate(ctx, sys); err != nil {
		t.Fatal(err)
	}
	if _, err := sys.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ('cluster.id', '"c-1"') ON CONFLICT (key) DO UPDATE SET value = '"c-1"'`); err != nil {
		t.Fatal(err)
	}
	r := &walRig{t: t, fake: newWalFake(), sys: sys, list: list, topo: walTopo{ins: topo}}
	o := &Ops{Service: pgSvc{in}, Log: slog.New(slog.DiscardHandler), ServerHost: "s1", Wal: r.fake, WalPollInterval: 5 * time.Millisecond, walOrphanUnit: 10 * time.Millisecond}
	o.preloadInstancesOverride = func(context.Context, string) ([]PreloadInstance, error) { return r.list, nil }
	o.preloadTopologyOverride = r.topo
	eng, err := task.NewEngine(task.NewMemStore(), o.Definitions(), task.Options{Holder: "h", Poll: time.Hour, Lease: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	o.SetEngine(eng)
	if _, _, err := o.Warmup().Service.Update(ctx, []byte(`{"enabled": true, "walMove": {"enabled": true, "orphanMinutes": 2}}`)); err != nil {
		t.Fatal(err)
	}
	r.o, r.eng = o, eng
	return r
}

func (r *walRig) wait(id int64, state task.State) task.Task {
	r.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		tk, err := r.eng.Get(context.Background(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		if tk.State == state {
			return tk
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("task %d is %s (%+v, detail %q), wanted %s", id, tk.State, tk.Error, tk.Detail, state)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

var ackReq = MoveWalRequest{Directory: walcheck.Root, AcknowledgeDowntime: true}

// The instances of a server: the own instance (a primary of a group without a standby) and two standbys.
func threeInstances() ([]PreloadInstance, []extregistry.Instance) {
	return []PreloadInstance{
		{ID: 1, Port: 5401, Role: "primary", Group: 1},
		{ID: 102, Port: 5502, Role: "standby", Group: 2},
		{ID: 101, Port: 5501, Role: "standby", Group: 3},
	}, []extregistry.Instance{{Server: "s1", ID: 1, Port: 5401, Role: "primary", Group: 1}, {Server: "s2", ID: 7, Port: 5600, Role: "primary", Group: 2, HasStandby: true}}
}

// A move: the standbys first, then the own instance, each prepared and run once, the root prepared before the first, and the task ends done.
func TestAMoveGoesStandbysFirstThenTheOwnInstance(t *testing.T) {
	list, topo := threeInstances()
	r := newWalRig(t, list, topo)
	req := ackReq
	req.AcknowledgePrimaryOutage = true
	tk, err := r.o.MoveWalDirectory(context.Background(), "admin", "s1", req)
	if err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Done)
	var runs []string
	for _, c := range r.fake.calls {
		if strings.HasPrefix(c, "run:") {
			runs = append(runs, c)
		}
	}
	if fmt.Sprint(runs) != "[run:101 run:102 run:1]" {
		t.Fatalf("the order of the runs: %v", runs)
	}
	if r.fake.calls[0] != "check" || r.fake.calls[1] != "prepare-root" {
		t.Fatalf("the root is checked and prepared before any instance is touched: %v", r.fake.calls[:4])
	}
	for _, id := range []int{1, 101, 102} {
		if r.fake.runs[id] != 1 {
			t.Fatalf("instance %d ran %d times", id, r.fake.runs[id])
		}
	}
}

// The refusals of the request: nothing is started, and the answer names the rule.
func TestTheRefusalsOfAMove(t *testing.T) {
	ctx := context.Background()
	check := func(name string, r *walRig, req MoveWalRequest, code problem.Code) {
		t.Helper()
		_, err := r.o.MoveWalDirectory(ctx, "admin", "s1", req)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != code {
			t.Fatalf("%s: want %s, got %v", name, code, err)
		}
		var n int64
		_ = r.sys.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.task WHERE kind = 'wal.move'`).Scan(&n)
		if n != 0 {
			t.Fatalf("%s: a task was made", name)
		}
	}
	list, topo := threeInstances()
	r := newWalRig(t, list, topo)
	check("no acknowledgement of the downtime", r, MoveWalRequest{Directory: walcheck.Root}, problem.ValidationFailed)
	check("another directory", r, MoveWalRequest{Directory: "/mnt/x", AcknowledgeDowntime: true}, problem.WalDirectoryUnusable)
	check("a primary without a standby needs its acknowledgement", r, ackReq, problem.ValidationFailed)
	r.fake.checkOK = false
	req := ackReq
	req.AcknowledgePrimaryOutage = true
	check("the root cannot be used", r, req, problem.WalDirectoryUnusable)
	// the primary of a group that has a ready standby: switch over first
	r2 := newWalRig(t, []PreloadInstance{{ID: 1, Port: 1, Role: "primary", Group: 1}}, []extregistry.Instance{{Server: "s1", ID: 1, Role: "primary", Group: 1, HasStandby: true}})
	check("switchover", r2, req, problem.WalMoveSwitchoverRequired)
	// the instance of the system database: never moved in place
	r3 := newWalRig(t, []PreloadInstance{{ID: 1, Port: 1, Role: "primary", Group: 0}}, []extregistry.Instance{{Server: "s1", ID: 1, Role: "primary", Group: 0}})
	check("system database", r3, req, problem.WalMoveSystemDatabase)
	// the switches
	r4 := newWalRig(t, list, topo)
	if _, _, err := r4.o.Warmup().Service.Update(ctx, []byte(`{"walMove": {"enabled": false}}`)); err != nil {
		t.Fatal(err)
	}
	check("the part is off", r4, req, problem.WarmupDisabled)
}

// A switch that goes off after the task was submitted neither pauses nor cancels it: the move of a stopped instance must end.
func TestAMoveEndsWhenTheSwitchesGoOff(t *testing.T) {
	list, topo := threeInstances()
	r := newWalRig(t, list, topo)
	req := ackReq
	req.AcknowledgePrimaryOutage = true
	r.fake.onRun = func(id int) {
		if id == 101 {
			if _, _, err := r.o.Warmup().Service.Update(context.Background(), []byte(`{"enabled": false}`)); err != nil {
				t.Error(err)
			}
		}
	}
	tk, err := r.o.MoveWalDirectory(context.Background(), "admin", "s1", req)
	if err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Done)
	if r.fake.runs[1] != 1 || r.fake.runs[102] != 1 {
		t.Fatalf("the instances after the switch went off: %v", r.fake.runs)
	}
}

// A move that failed after the point of no return is paused, never failed; one that was rolled back fails with its own code; a server that does not
// answer pauses the task; an instance that is already below the root is skipped.
func TestTheEndsOfAMove(t *testing.T) {
	ctx := context.Background()
	one := []PreloadInstance{{ID: 101, Port: 5501, Role: "standby", Group: 3}}
	topo := []extregistry.Instance{}
	t.Run("past the point of no return the task is paused", func(t *testing.T) {
		r := newWalRig(t, one, topo)
		r.fake.onRun = func(id int) { r.fake.state[id] = "failed"; r.fake.passed[id] = true }
		tk, err := r.o.MoveWalDirectory(ctx, "admin", "s1", ackReq)
		if err != nil {
			t.Fatal(err)
		}
		got := r.wait(tk.ID, task.Paused)
		if got.Mark == "" {
			t.Fatalf("a committed task has its mark: %+v", got)
		}
	})
	t.Run("a rollback fails the task with its code", func(t *testing.T) {
		r := newWalRig(t, one, topo)
		r.fake.onRun = func(id int) { r.fake.state[id] = "failed" }
		tk, err := r.o.MoveWalDirectory(ctx, "admin", "s1", ackReq)
		if err != nil {
			t.Fatal(err)
		}
		got := r.wait(tk.ID, task.Failed)
		if got.Error == nil || got.Error.Code != CodeWalMoveRolledBack {
			t.Fatalf("error: %+v", got.Error)
		}
	})
	t.Run("a server that does not answer pauses the task", func(t *testing.T) {
		r := newWalRig(t, one, topo)
		r.fake.onRun = func(int) { r.fake.unreach = true }
		tk, err := r.o.MoveWalDirectory(ctx, "admin", "s1", ackReq)
		if err != nil {
			t.Fatal(err)
		}
		r.wait(tk.ID, task.Paused)
	})
	t.Run("an instance already below the root is skipped", func(t *testing.T) {
		r := newWalRig(t, one, topo)
		r.fake.belowRoot[101] = true
		tk, err := r.o.MoveWalDirectory(ctx, "admin", "s1", ackReq)
		if err != nil {
			t.Fatal(err)
		}
		r.wait(tk.ID, task.Done)
		if r.fake.runs[101] != 0 {
			t.Fatal("an instance that is already below the root was moved")
		}
	})
}

// The facts of the WAL device (the push warning and the alert diskSpaceLow of the purpose wal): only the instances that keep their WAL below the root count,
// a server whose root is not mounted or whose instances keep it in the data directory gives none.
func TestTheFactsOfTheWalDevice(t *testing.T) {
	list := []PreloadInstance{{ID: 1, Port: 1, Role: "primary", Group: 1}, {ID: 101, Port: 2, Role: "standby", Group: 2}, {ID: 102, Port: 3, Role: "primary", Group: 3}}
	topo := []extregistry.Instance{{Server: "s1", ID: 1, Role: "primary", Group: 1, HasStandby: true}}
	r := newWalRig(t, list, topo)
	ctx := context.Background()
	if _, _, _, ok := r.o.WalDeviceFacts(ctx, "s1"); ok {
		t.Fatal("instances that keep their WAL in the data directory gave facts")
	}
	r.fake.markers = map[int]string{1: "ok", 101: "ok"}
	free, n, st, ok := r.o.WalDeviceFacts(ctx, "s1")
	if !ok || n != 2 || st != 1 || free != 1<<40 {
		t.Fatalf("facts: %d %d %d %v", free, n, st, ok)
	}
	r.fake.checkOK = false
	if _, _, _, ok := r.o.WalDeviceFacts(ctx, "s1"); ok {
		t.Fatal("a root that is not mounted gave facts")
	}
}

// The reads of the console (getWalDirectory) and of the alerts (the facts of the device) are no run of a task, so their calls carry no fence header: they go
// through WalState, because the internal API refuses POST /wal/move without the header. (The cluster test of the move found that the answer of
// getWalDirectory had no instance for any server but the leader's.)
func TestTheReadsOfTheWalDirectoryGoThroughTheCallWithoutAFence(t *testing.T) {
	list := []PreloadInstance{{ID: 1, Port: 1, Role: "standby", Group: 1}, {ID: 101, Port: 2, Role: "standby", Group: 2}}
	r := newWalRig(t, list, nil)
	r.fake.markers = map[int]string{1: "ok", 101: "ok"}
	ctx := context.Background()
	st, err := r.o.GetWalDirectory(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Instances) != 2 {
		t.Fatalf("the instances: %v", st.Instances)
	}
	if _, n, _, ok := r.o.WalDeviceFacts(ctx, "s1"); !ok || n != 2 {
		t.Fatalf("the facts: %d %v", n, ok)
	}
	r.fake.mu.Lock()
	defer r.fake.mu.Unlock()
	if r.fake.stateReads == 0 {
		t.Fatal("no read went through WalState")
	}
}

// The slots of active live transfers on the instances that keep their WAL below the root are the allowance of the push (phase 24, R8): slots times
// liveTransfer.maxRetainedWalBytes. Needs a PostgreSQL instance. The record has no mode: a push needs a connection that this record does not have.
func TestTheWalAllowanceCountsTheSlotsOfActiveTransfers(t *testing.T) {
	list := []PreloadInstance{{ID: 1, Port: 1, Role: "primary", Group: 1}, {ID: 101, Port: 2, Role: "primary", Group: 2}}
	r := newWalRig(t, list, nil)
	ctx := context.Background()
	r.fake.markers = map[int]string{1: "ok"} // only instance 1 keeps its WAL below the root
	var id int64
	if err := r.sys.QueryRow(ctx, `INSERT INTO kingres_cp.live_transfer (direction, database_name, state, name_hex, cluster_id, options, created_by, created_by_oid)
		VALUES ('out', 'shop', 'streaming', '0123abcd', 'c-1', '{}', 'alice', 16401) RETURNING transfer_id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, o := range []struct {
		name string
		node int
	}{{"main", 1}, {"sync", 1}, {"other", 101}} {
		if _, err := r.sys.Exec(ctx, `INSERT INTO kingres_cp.live_transfer_object (transfer_id, side, kind, name, node_id, state) VALUES ($1, 'source', 'slot', $2, $3, 'created')`, id, o.name, o.node); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.o.WalAllowanceBytes(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if want := 2 * livetransfer.Defaults().MaxRetainedWalBytes; got != want {
		t.Errorf("allowance %d, want %d (two slots on instance 1; instance 101 keeps its WAL elsewhere)", got, want)
	}
	// The size check of a move counts the same slots.
	if _, need, err := r.o.planWalMove(ctx, "s1", true); err == nil {
		if need < 2*livetransfer.Defaults().MaxRetainedWalBytes {
			t.Errorf("the need of the move %d does not include the allowance", need)
		}
	}
}
