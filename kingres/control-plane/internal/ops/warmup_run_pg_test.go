// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// A server for the tests of the run: the inspect of one server with one instance (a primary of the map group), and the slice calls, which need `slices`
// calls to finish and can be held.
type runFake struct {
	mu     sync.Mutex
	slices int
	calls  int
	stops  []wire.WarmStopRequest
	hold   chan struct{} // when set, a slice waits for it (or for its context)
}

func (f *runFake) Inspect(_ context.Context, server string, req wire.WarmInspectRequest) (wire.WarmInspectResponse, error) {
	in := wire.WarmInstanceInspect{InstanceID: 1, Port: 5401, Role: "primary", Group: 0,
		Settings: map[string]wire.WarmSetting{"shared_buffers": {Setting: "262144", Unit: "8kB"}, "block_size": {Setting: "8192"}}}
	for _, d := range req.Databases {
		for _, p := range d.Policies {
			in.Policies = append(in.Policies, wire.WarmPolicyState{PolicyID: p.PolicyID, Database: d.Name, State: "ok", Relations: 2, ExpectedBytes: 100 << 20, ExpectedExact: req.Exact})
		}
	}
	return wire.WarmInspectResponse{Instances: []wire.WarmInstanceInspect{in}}, nil
}

func (f *runFake) Slice(ctx context.Context, _ string, req wire.WarmSliceRequest) (wire.WarmSliceResponse, error) {
	f.mu.Lock()
	f.calls++
	n, hold := f.calls, f.hold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return wire.WarmSliceResponse{}, ctx.Err()
		}
	}
	if n < f.slices {
		p := req.Databases[0].Policies[0]
		return wire.WarmSliceResponse{Outcome: "gaveWay", PolicyID: p.PolicyID, Cursor: wire.WarmCursor{PolicyID: p.PolicyID, PlanSignature: "p", Ordinal: n}, Chunks: 1, BlocksPassed: 10, Relations: 1}, nil
	}
	return wire.WarmSliceResponse{Outcome: "done", Chunks: 1, BlocksPassed: 10, Relations: 1}, nil
}

func (f *runFake) Stop(_ context.Context, _ string, req wire.WarmStopRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, req)
	return nil
}

func (f *runFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type runRig struct {
	t    *testing.T
	o    *Ops
	eng  *task.Engine
	fake *runFake
	sys  *pgx.Conn
}

func newRunRig(t *testing.T) *runRig {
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
	f := &runFake{slices: 1}
	o := &Ops{Service: pgSvc{in}, Log: slog.New(slog.DiscardHandler), ServerHost: "s1", WarmInspector: f, WarmSlicer: sliceAdapter{f}}
	eng, err := task.NewEngine(task.NewMemStore(), o.Definitions(), task.Options{Holder: "h", Poll: time.Hour, Lease: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	o.SetEngine(eng)
	r := &runRig{t: t, o: o, eng: eng, fake: f, sys: sys}
	if _, _, err := o.Warmup().Service.Update(ctx, []byte(`{"enabled": true, "manual": {"enabled": true}}`)); err != nil {
		t.Fatal(err)
	}
	r.exec(`INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'admin')`)
	r.exec(`INSERT INTO kingres_cp.warm_policy (database_name, schema_name, table_name, binding, bound_database_oid, bound_table_oid, bound_relkind, bound_signature, bound_by, created_by, updated_by)
		VALUES ('shop', 'public', 'orders', 'ok', 1, 2, 'r', 'sig', 'admin', 'admin', 'admin')`)
	return r
}

// sliceAdapter is the Slicer of the leader over the fake.
type sliceAdapter struct{ f *runFake }

func (a sliceAdapter) Slice(ctx context.Context, s string, r wire.WarmSliceRequest) (wire.WarmSliceResponse, error) {
	return a.f.Slice(ctx, s, r)
}
func (a sliceAdapter) Stop(ctx context.Context, s string, r wire.WarmStopRequest) error {
	return a.f.Stop(ctx, s, r)
}

func (r *runRig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.sys.Exec(context.Background(), q, args...); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

func (r *runRig) run(id int64) warmup.Run {
	r.t.Helper()
	v, err := r.o.Warmup().GetRun(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *runRig) waitRun(id int64, state string) warmup.Run {
	r.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		v := r.run(id)
		if v.State == state {
			return v
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("run %d is %q (paused %v), wanted %q: %+v", id, v.State, v.Paused, state, v.Items)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *runRig) waitTask(id int64, state task.State) task.Task {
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
			r.t.Fatalf("task %d is %s (%+v), wanted %s", id, tk.State, tk.Error, state)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *runRig) start() (task.Task, int64) {
	r.t.Helper()
	tk, err := r.o.StartWarmupRun(context.Background(), "ops", warmup.RunRequest{})
	if err != nil {
		r.t.Fatal(err)
	}
	var id int64
	if err := r.sys.QueryRow(context.Background(), `SELECT max(id) FROM kingres_cp.warm_run`).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	return tk, id
}

// A run goes from the start to its end through the task: the plan, the warm step and the record, the run's task attached, one run at a time.
func TestAManualRunGoesFromTheStartToItsEnd(t *testing.T) {
	r := newRunRig(t)
	r.fake.slices = 3
	r.fake.hold = make(chan struct{})
	tk, id := r.start()
	if tk.Kind != KindWarmupRun || tk.SubjectType != "warmup" || tk.SubjectID != "run" || tk.State != task.Running {
		t.Fatalf("task %+v", tk)
	}
	if v := r.run(id); v.TaskID == nil || *v.TaskID != tk.ID {
		t.Errorf("the task is not recorded: %+v", v.TaskID)
	}
	waitFor(t, func() bool { return r.fake.count() >= 1 })
	// A second run while this one works: 409 with the run named; the table of rows still has one run.
	if _, err := r.o.StartWarmupRun(context.Background(), "ops", warmup.RunRequest{}); !isProblemCode(err, problem.WarmupRunInProgress) {
		t.Fatalf("a second start: %v", err)
	}
	var n int
	if err := r.sys.QueryRow(context.Background(), `SELECT count(*) FROM kingres_cp.warm_run`).Scan(&n); err != nil || n != 1 {
		t.Errorf("a refused start left a run behind: %d %v", n, err)
	}
	close(r.fake.hold)
	v := r.waitRun(id, "succeeded")
	r.waitTask(tk.ID, task.Done)
	if len(v.Items) != 1 || v.Items[0].State != "succeeded" || v.Items[0].BlocksRead != 30 || v.Totals.Relations != 3 || v.FinishedAt == nil {
		t.Errorf("run %+v", v)
	}
	// After the end the next run starts.
	r.fake.hold = nil
	r.fake.mu.Lock()
	r.fake.calls = 0
	r.fake.slices = 1
	r.fake.mu.Unlock()
	if _, id2 := r.start(); id2 == id {
		t.Error("the same run")
	} else {
		r.waitRun(id2, "succeeded")
	}
}

func isProblemCode(err error, code problem.Code) bool {
	p, ok := err.(*problem.Problem)
	return ok && p.Code == code
}

// While the part manual is off no run is made (rule 1): the refusal comes before a row or a task, and nothing was asked of a server.
func TestNoRunIsMadeWhileTheSwitchIsOff(t *testing.T) {
	r := newRunRig(t)
	if _, _, err := r.o.Warmup().Service.Update(context.Background(), []byte(`{"manual": {"enabled": false}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.o.StartWarmupRun(context.Background(), "ops", warmup.RunRequest{}); !isProblemCode(err, problem.WarmupDisabled) {
		t.Fatalf("start: %v", err)
	}
	var n int
	if err := r.sys.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM kingres_cp.warm_run) + (SELECT count(*) FROM kingres_cp.task WHERE kind = 'memory.run')`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows %d %v", n, err)
	}
	if r.fake.count() != 0 {
		t.Error("a server was asked")
	}
}

// The manual pause: the instance waits at its next slice; the resume lets it go on; the task is not paused (the run is).
func TestPausingAndResumingARun(t *testing.T) {
	r := newRunRig(t)
	r.fake.slices = 2
	r.fake.hold = make(chan struct{})
	tk, id := r.start()
	waitFor(t, func() bool { return r.fake.count() >= 1 })
	v, err := r.o.PauseWarmupRun(context.Background(), id)
	if err != nil || !v.Paused {
		t.Fatalf("pause: %v %+v", err, v)
	}
	close(r.fake.hold) // the slice in flight ends; the next one is not sent
	waitFor(t, func() bool {
		run := r.run(id)
		return len(run.Items) == 1 && run.Items[0].WaitingReason != nil
	})
	calls := r.fake.count()
	time.Sleep(1500 * time.Millisecond)
	if r.fake.count() != calls {
		t.Errorf("a slice was sent while the run was paused: %d -> %d", calls, r.fake.count())
	}
	if got, _ := r.eng.Get(context.Background(), tk.ID); got.State != task.Running {
		t.Errorf("a manual pause pauses the run, not the task: %s", got.State)
	}
	if v, err = r.o.ResumeWarmupRun(context.Background(), id); err != nil || v.Paused {
		t.Fatalf("resume: %v %+v", err, v)
	}
	r.waitRun(id, "succeeded")
	if _, err := r.o.PauseWarmupRun(context.Background(), id); !isProblemCode(err, problem.WarmupRunFinished) {
		t.Errorf("pause after the end: %v", err)
	}
}

// M13 and M16: a run whose task the poll loop claims pauses itself and waits for a click; the click resumes the task and runs it again; and when the
// loop takes the resumed task once more, the resume is repeated.
func TestARunClaimedByThePollLoopPausesItselfAndIsResumed(t *testing.T) {
	r := newRunRig(t)
	ctx := context.Background()
	id, in, err := r.o.PrepareWarmupRun(ctx, "ops", warmup.RunRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// The engine's loop takes the task (no marker): the plan step is short and runs, the warm step pauses the task.
	tk, err := r.eng.Submit(ctx, KindWarmupRun, task.Subject{Type: "warmup", ID: "run"}, in, "ops")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.o.Warmup().AttachRunTask(ctx, id, tk.ID); err != nil {
		t.Fatal(err)
	}
	if ran, err := r.eng.RunOnce(ctx); err != nil || !ran {
		t.Fatalf("RunOnce %v %v", ran, err)
	}
	r.waitTask(tk.ID, task.Paused)
	v := r.run(id)
	if v.State != "paused" || !v.Paused || v.PauseReason == nil || *v.PauseReason != warmup.PauseClaimedByLoop || v.Items[0].State != "pending" {
		t.Fatalf("the run after the claim: %+v", v)
	}
	if r.fake.count() != 0 {
		t.Fatal("a slice was sent by a step that the poll loop claimed")
	}
	got, _ := r.eng.Get(ctx, tk.ID)
	if got.Detail == "" {
		t.Error("the note of the pause is not on the task")
	}
	// The click: the task is resumed and run in a goroutine of the phase, and the run goes to its end.
	if _, err := r.o.ResumeWarmupRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.waitRun(id, "succeeded")
	r.waitTask(tk.ID, task.Done)
}

// The retry of the resume: the check that follows a resume finds the run paused again for the same reason (the loop took the task between the resume and
// the claim) and resumes it again, up to three times, then leaves it.
func TestAResumeThatThePollLoopTookIsRepeated(t *testing.T) {
	r := newRunRig(t)
	ctx := context.Background()
	oldCheck := warmupResumeCheck
	warmupResumeCheck = 20 * time.Millisecond
	defer func() { warmupResumeCheck = oldCheck }()
	id, in, err := r.o.PrepareWarmupRun(ctx, "ops", warmup.RunRequest{})
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := r.eng.Submit(ctx, KindWarmupRun, task.Subject{Type: "warmup", ID: "run"}, in, "ops")
	_ = r.o.Warmup().AttachRunTask(ctx, id, tk.ID)
	if _, err := r.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	r.waitTask(tk.ID, task.Paused)
	// The state after a resume that lost the race: the run paused again with the reason, the task paused. checkResumed resumes it.
	r.o.checkResumed(id, tk.ID, 0)
	r.waitRun(id, "succeeded")
	// A run that is not paused for that reason is left alone.
	before := r.fake.count()
	r.o.checkResumed(id, tk.ID, 0)
	if r.fake.count() != before {
		t.Error("a finished run was resumed")
	}
	if got := warmupResumeTries; got != 3 {
		t.Errorf("tries %d", got)
	}
}

// A cancel ends the run: the slice in flight is stopped at its next chunk, the items are canceled and the run is canceled.
func TestCancelingARun(t *testing.T) {
	r := newRunRig(t)
	r.fake.hold = make(chan struct{})
	tk, id := r.start()
	waitFor(t, func() bool { return r.fake.count() >= 1 })
	if err := r.eng.Cancel(context.Background(), tk.ID); err != nil {
		t.Fatal(err)
	}
	v := r.waitRun(id, "canceled")
	r.waitTask(tk.ID, task.Failed)
	if v.Items[0].State != "canceled" || v.FinishedAt == nil {
		t.Errorf("run %+v", v)
	}
	r.fake.mu.Lock()
	stops := append([]wire.WarmStopRequest(nil), r.fake.stops...)
	r.fake.mu.Unlock()
	if len(stops) == 0 || stops[0].Token != warmup.RunToken(id) {
		t.Errorf("the servers were not told to stop: %+v", stops)
	}
	// Nothing is left that holds the next run.
	r.fake.hold = nil
	r.fake.mu.Lock()
	r.fake.slices = 1
	r.fake.mu.Unlock()
	if _, id2 := r.start(); id2 == id {
		t.Error("same run")
	}
}

// Rule 2: a part that is switched off while a run works ends the run canceled, with the reason; the policies and the settings stay as they were.
func TestSwitchingTheManualPartOffEndsARun(t *testing.T) {
	r := newRunRig(t)
	r.fake.slices = 1000
	tk, id := r.start()
	waitFor(t, func() bool { return r.fake.count() >= 2 })
	if _, _, err := r.o.Warmup().Service.Update(context.Background(), []byte(`{"manual": {"enabled": false}}`)); err != nil {
		t.Fatal(err)
	}
	v := r.waitRun(id, "canceled")
	r.waitTask(tk.ID, task.Failed)
	var code *string
	if err := r.sys.QueryRow(context.Background(), `SELECT error_code FROM kingres_cp.warm_run WHERE id = $1`, id).Scan(&code); err != nil || code == nil || *code != "switched_off" {
		t.Errorf("the reason: %v %v", code, err)
	}
	if v.Items[0].State != "canceled" {
		t.Errorf("items %+v", v.Items)
	}
	calls := r.fake.count()
	time.Sleep(1200 * time.Millisecond)
	if r.fake.count() != calls {
		t.Error("slices went on after the switch was off")
	}
	var policies int
	if err := r.sys.QueryRow(context.Background(), `SELECT count(*) FROM kingres_cp.warm_policy`).Scan(&policies); err != nil || policies != 1 {
		t.Errorf("policies %d", policies)
	}
}

// A run that was paused for longer than limits.maxPauseMinutes ends canceled with the reason; one that was not paused that long is left.
func TestARunPausedForTooLongIsEnded(t *testing.T) {
	r := newRunRig(t)
	r.fake.hold = make(chan struct{})
	tk, id := r.start()
	waitFor(t, func() bool { return r.fake.count() >= 1 })
	if _, err := r.o.PauseWarmupRun(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := r.o.ExpireWarmupRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v := r.run(id); v.State != "running" {
		t.Fatalf("a run paused a moment ago was ended: %+v", v)
	}
	if on, err := r.o.HasPausedWarmupRun(context.Background()); err != nil || !on {
		t.Errorf("the gate of the job: %v %v", on, err)
	}
	r.exec(`UPDATE kingres_cp.warm_run SET paused_at = now() - interval '5 hours' WHERE id = $1`, id)
	if err := r.o.ExpireWarmupRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	v := r.waitRun(id, "canceled")
	r.waitTask(tk.ID, task.Failed)
	var code *string
	if err := r.sys.QueryRow(context.Background(), `SELECT error_code FROM kingres_cp.warm_run WHERE id = $1`, id).Scan(&code); err != nil || code == nil || *code != "paused_too_long" {
		t.Errorf("the reason: %v %v (%+v)", code, err, v)
	}
	if on, _ := r.o.HasPausedWarmupRun(context.Background()); on {
		t.Error("the job is still wanted after the run ended")
	}
}

// pauseAllWarming and a switch that goes off tell every server to stop the slices that run.
func TestAStopOfAllWarmingReachesTheServers(t *testing.T) {
	r := newRunRig(t)
	r.o.WarmupStopAll(context.Background())
	r.fake.mu.Lock()
	defer r.fake.mu.Unlock()
	if len(r.fake.stops) != 1 || !r.fake.stops[0].All {
		t.Errorf("stops %+v", r.fake.stops)
	}
	_ = fmt.Sprint
}

// O6: a run that starts, and a run that resumes, tell the keeper which instances it works on, so that the passes of the keeper there end at their next
// slice (the keeper itself keeps away from them while a run works there, which the tests of the keeper cover).
func TestARunStopsTheKeepersPassesOnItsInstances(t *testing.T) {
	r := newRunRig(t)
	var mu sync.Mutex
	var got [][]warmup.Key
	r.o.WarmKeeperPreempt = func(_ context.Context, keys []warmup.Key) {
		mu.Lock()
		got = append(got, keys)
		mu.Unlock()
	}
	r.fake.slices = 1
	_, id := r.start()
	r.waitRun(id, "succeeded")
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || len(got[0]) != 1 || got[0][0].ServerID == "" || got[0][0].InstanceID == 0 {
		t.Fatalf("preempt calls %+v: the run names its instances once", got)
	}
}
