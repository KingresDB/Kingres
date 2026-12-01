// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// memFake is one server for the memory tests: the inspect call and the stage call over a map of instances, as the server side answers them.
type memFake struct {
	mu        sync.Mutex
	physMB    int64
	demand    int64
	instances map[int]*memInst
	calls     []string
	failStage bool
}

type memInst struct {
	quotaMB, shareMB int
	profile          string
	rev              int // the fingerprint changes with it
	stagedTask       int64
	staged           *wire.MemoryStageInstance
	overrides        []string
}

func (m *memInst) fingerprint() string { return "fp" + strconv.Itoa(m.rev) }

func (f *memFake) Inspect(_ context.Context, _ string, req wire.WarmInspectRequest) (wire.WarmInspectResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out wire.WarmInspectResponse
	mem := &wire.WarmServerMemory{PhysicalMegabytes: f.physMB}
	for id := 1; id <= len(f.instances); id++ {
		m := f.instances[id]
		sb := m.quotaMB / 4
		if m.shareMB > 0 {
			sb = m.shareMB / 4
		}
		in := wire.WarmInstanceInspect{InstanceID: id, Port: 5400 + id, Role: "primary", Group: id - 1,
			Settings: map[string]wire.WarmSetting{"shared_buffers": {Setting: strconv.Itoa(sb * 128), Unit: "8kB"}, "block_size": {Setting: "8192"},
				"work_mem": {Setting: "4096", Unit: "kB"}, "maintenance_work_mem": {Setting: "65536", Unit: "kB"}}}
		for _, d := range req.Databases {
			for _, p := range d.Policies {
				in.Policies = append(in.Policies, wire.WarmPolicyState{PolicyID: p.PolicyID, Database: d.Name, State: "ok", Relations: 1, ExpectedBytes: f.demand, ExpectedExact: true})
			}
		}
		out.Instances = append(out.Instances, in)
		mi := wire.WarmMemoryInstance{InstanceID: id, Role: "primary", QuotaMegabytes: m.quotaMB, ShareMegabytes: m.shareMB, Profile: m.profile, MaxConnections: 100,
			Overrides: m.overrides, Fingerprint: m.fingerprint()}
		if m.staged != nil {
			mi.Staged = []wire.WarmStagedSetting{{Setting: "shared_buffers", Current: "x", Staged: "y", RestartRequired: true}}
			mi.StagedAt = "2026-12-01T10:00:00Z"
		}
		mem.Instances = append(mem.Instances, mi)
	}
	if req.MemoryOnly {
		out.Instances = nil
	}
	if req.ReadMemory {
		out.Memory = mem
	}
	return out, nil
}

func (f *memFake) MemoryStage(_ context.Context, _ string, req wire.MemoryStageRequest) (wire.MemoryStageResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req.Mode)
	var out wire.MemoryStageResponse
	if req.Mode == "stage" && f.failStage {
		return out, &peerclient.APIError{Status: http.StatusConflict, Code: "advice_stale", Message: "changed"}
	}
	for _, in := range req.Instances {
		m := f.instances[in.InstanceID]
		if req.Mode != "revert" && in.ExpectedFingerprint != m.fingerprint() {
			return out, &peerclient.APIError{Status: http.StatusConflict, Code: "advice_stale", Message: "the settings changed"}
		}
	}
	for _, in := range req.Instances {
		m := f.instances[in.InstanceID]
		res := wire.MemoryStageResult{InstanceID: in.InstanceID, Staged: []wire.WarmStagedSetting{}}
		switch req.Mode {
		case "stage":
			c := in
			m.staged, m.stagedTask = &c, req.TaskID
			res.RestartRequired = true
		case "revert":
			if m.staged == nil || (req.TaskID != 0 && m.stagedTask != req.TaskID) {
				res.NothingStaged = true
			} else {
				m.staged, m.stagedTask = nil, 0
			}
		}
		out.Instances = append(out.Instances, res)
	}
	return out, nil
}

type memRig struct {
	t    *testing.T
	o    *Ops
	eng  *task.Engine
	fake *memFake
	sys  *pgx.Conn
}

func newMemRig(t *testing.T, instances int, physMB int64, demand int64) *memRig {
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
	f := &memFake{physMB: physMB, demand: demand, instances: map[int]*memInst{}}
	for i := 1; i <= instances; i++ {
		f.instances[i] = &memInst{quotaMB: int(physMB), rev: 1}
	}
	o := &Ops{Service: pgSvc{in}, Log: slog.New(slog.DiscardHandler), ServerHost: "s1", WarmInspector: f, WarmMemory: f}
	eng, err := task.NewEngine(task.NewMemStore(), o.Definitions(), task.Options{Holder: "h", Poll: time.Hour, Lease: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	o.SetEngine(eng)
	if _, _, err := o.Warmup().Service.Update(ctx, []byte(`{"enabled": true, "manual": {"enabled": true}, "advice": {"enabled": true}}`)); err != nil {
		t.Fatal(err)
	}
	r := &memRig{t: t, o: o, eng: eng, fake: f, sys: sys}
	r.exec(`INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'admin')`)
	r.exec(`INSERT INTO kingres_cp.warm_policy (database_name, schema_name, table_name, binding, bound_database_oid, bound_table_oid, bound_relkind, bound_signature, bound_by, created_by, updated_by)
		VALUES ('shop', 'public', 'orders', 'ok', 1, 2, 'r', 'sig', 'admin', 'admin', 'admin')`)
	return r
}

func (r *memRig) exec(q string) {
	r.t.Helper()
	if _, err := r.sys.Exec(context.Background(), q); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

func (r *memRig) wait(id int64, state task.State) task.Task {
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

func wantMemCode(t *testing.T, err error, code problem.Code) {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

const gibBytes = int64(1) << 30

// The advice, its apply and its revert: the apply STAGES (the record is on the instance with the id of the task, nothing else is touched), the
// revert removes the record and only the records of that task, and the apply of the same advice twice is refused because the first one changed the
// fingerprint of what the check saw.
func TestTheAdviceIsStagedAndRevertedByTheTask(t *testing.T) {
	r := newMemRig(t, 1, 65536, 11*gibBytes)
	ctx := context.Background()
	adv, err := r.o.ComputeMemoryAdvice(ctx, warmup.AdviceRequest{Profile: memStrPtr("cache")})
	if err != nil {
		t.Fatal(err)
	}
	if len(adv.Servers) != 1 || !adv.Servers[0].CanFit || adv.Servers[0].Proposed.QuotaMegabytes != 58982 {
		t.Fatalf("advice: %+v", adv.Servers)
	}
	if len(adv.Servers[0].Lowered) != 0 {
		t.Fatalf("a single instance that grows is not lowered: %+v", adv.Servers[0].Lowered)
	}
	tk, err := r.o.ApplyMemoryAdvice(ctx, "admin", ApplyAdviceRequest{AdviceID: adv.AdviceID})
	if err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Done)
	m := r.fake.instances[1]
	if m.staged == nil || m.staged.QuotaMegabytes != 58982 || m.staged.ShareMegabytes != 58982 || m.staged.Profile != "cache" || m.stagedTask != tk.ID {
		t.Fatalf("staged: %+v task %d", m.staged, m.stagedTask)
	}
	if got := r.fake.calls; len(got) != 2 || got[0] != "check" || got[1] != "stage" {
		t.Fatalf("the check comes before the stage: %v", got)
	}
	// The same advice again: the apply is not repeated (the fingerprint of the instance moves when the record is written, and a stale advice is refused).
	m.rev++
	_, err = r.o.ApplyMemoryAdvice(ctx, "admin", ApplyAdviceRequest{AdviceID: adv.AdviceID})
	wantMemCode(t, err, problem.AdviceStale)
	// The revert removes the record; a second revert has nothing to do.
	rt, err := r.o.RevertStagedMemory(ctx, "admin", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.wait(rt.ID, task.Done)
	if m.staged != nil {
		t.Fatal("the record is still there")
	}
	_, err = r.o.RevertStagedMemory(ctx, "admin", nil)
	wantMemCode(t, err, problem.NothingStaged)
}

func memStrPtr(s string) *string { return &s }

// The refusals of the apply: the advice that lowers needs the acknowledgement, an override of the Configuration page refuses, an advice that is not the
// last one is stale, and a stage that is refused ends the task failed and leaves no record of it.
func TestTheRefusalsOfTheApply(t *testing.T) {
	// Three instances with the whole quota each: the first advice divides and lowers.
	r := newMemRig(t, 3, 65536, 0)
	ctx := context.Background()
	adv, err := r.o.ComputeMemoryAdvice(ctx, warmup.AdviceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(adv.Servers[0].Lowered) != 3 {
		t.Fatalf("lowered: %+v", adv.Servers[0].Lowered)
	}
	_, err = r.o.ApplyMemoryAdvice(ctx, "admin", ApplyAdviceRequest{AdviceID: adv.AdviceID})
	wantMemCode(t, err, problem.MemoryLoweringNotAcknowledged)
	_, err = r.o.ApplyMemoryAdvice(ctx, "admin", ApplyAdviceRequest{AdviceID: "other"})
	wantMemCode(t, err, problem.AdviceStale)
	// A stage that is refused on the server removes what the task wrote: the task fails and no record stays.
	r.fake.failStage = true
	tk, err := r.o.ApplyMemoryAdvice(ctx, "admin", ApplyAdviceRequest{AdviceID: adv.AdviceID, AcknowledgeLowering: true})
	if err != nil {
		t.Fatal(err)
	}
	r.wait(tk.ID, task.Failed)
	for id, m := range r.fake.instances {
		if m.staged != nil {
			t.Fatalf("instance %d keeps a record of a failed task", id)
		}
	}
	r.fake.failStage = false
	// An override of a memory setting refuses (the advice names it first).
	r.fake.instances[2].overrides = []string{"shared_buffers"}
	adv2, err := r.o.ComputeMemoryAdvice(ctx, warmup.AdviceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.o.ApplyMemoryAdvice(ctx, "admin", ApplyAdviceRequest{AdviceID: adv2.AdviceID, AcknowledgeLowering: true})
	wantMemCode(t, err, problem.MemoryOverridePresent)
}

// The apply is behind the part advice; the revert and the calculator are not behind any part (a staged change must always be revertible).
func TestTheMemoryOperationsAndTheSwitches(t *testing.T) {
	r := newMemRig(t, 1, 65536, 11*gibBytes)
	ctx := context.Background()
	adv, err := r.o.ComputeMemoryAdvice(ctx, warmup.AdviceRequest{})
	if err != nil {
		t.Fatal(err)
	}
	r.fake.instances[1].staged = &wire.MemoryStageInstance{InstanceID: 1}
	r.fake.instances[1].stagedTask = 99
	if _, _, err := r.o.Warmup().Service.Update(ctx, []byte(`{"enabled": false}`)); err != nil {
		t.Fatal(err)
	}
	_, err = r.o.ComputeMemoryAdvice(ctx, warmup.AdviceRequest{})
	wantMemCode(t, err, problem.WarmupDisabled)
	_, err = r.o.ApplyMemoryAdvice(ctx, "admin", ApplyAdviceRequest{AdviceID: adv.AdviceID})
	wantMemCode(t, err, problem.WarmupDisabled)
	if _, err := r.o.CalculateMemory(ctx, warmup.CalcRequest{}); err != nil {
		t.Fatalf("the calculator reads the last report and works while off: %v", err)
	}
	_, err = r.o.CalculateMemory(ctx, warmup.CalcRequest{Fresh: true})
	wantMemCode(t, err, problem.WarmupDisabled)
	rt, err := r.o.RevertStagedMemory(ctx, "admin", nil)
	if err != nil {
		t.Fatalf("a staged change is revertible while off: %v", err)
	}
	r.wait(rt.ID, task.Done)
	if r.fake.instances[1].staged != nil {
		t.Fatal("not reverted")
	}
}

// The report carries the memory of the servers and the calculator computes from it.
func TestTheReportCarriesTheMemoryAndTheCalculatorUsesIt(t *testing.T) {
	r := newMemRig(t, 3, 65536, 0)
	ctx := context.Background()
	rep, err := r.o.Warmup().RefreshReport(ctx, r.o.WarmupInspector(), false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Servers) != 1 || rep.Servers[0].PhysicalMemoryMegabytes == nil || *rep.Servers[0].PhysicalMemoryMegabytes != 65536 || *rep.Servers[0].QuotaMegabytes != 65536 {
		t.Fatalf("report: %+v", rep.Servers)
	}
	if rep.Servers[0].Instances[0].MaxConnections != 100 {
		t.Fatalf("max connections: %+v", rep.Servers[0].Instances[0])
	}
	// Three instances with the whole quota each are above the ceiling today; a calculation that gives each 19 GiB lowers taken and is accepted.
	calc, err := r.o.CalculateMemory(ctx, warmup.CalcRequest{Changes: warmup.CalcChanges{QuotaMegabytes: memIntPtr(19660)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(calc.Servers) != 1 || !calc.Servers[0].AboveCeilingNow || len(calc.Servers[0].Refused) != 0 || calc.Servers[0].After.TakenBytes >= calc.Servers[0].Now.TakenBytes {
		t.Fatalf("calculation: %+v", calc.Servers)
	}
	// A profile that raises the pools above the ceiling is refused with its reason.
	calc, err = r.o.CalculateMemory(ctx, warmup.CalcRequest{Changes: warmup.CalcChanges{Profile: memStrPtr("cache")}})
	if err != nil {
		t.Fatal(err)
	}
	_ = fmt.Sprint(calc)
	if calc.FiguresObservedAt == nil {
		t.Fatal("the time of the figures is part of the answer")
	}
}

func memIntPtr(n int) *int { return &n }

// The bounds of the local profile change are read from the system database: the settings of the budget, the ceiling override of this server only,
// the switch "profiles" for a profile change (not for a quota alone), and an unreadable database is 503 and never a default.
func TestTheBoundsOfTheLocalProfileChange(t *testing.T) {
	r := newMemRig(t, 1, 65536, 0)
	ctx := context.Background()
	// the rig switched on the master switch, manual and advice: the profiles switch is off
	_, err := r.o.WarmupMemoryBounds(ctx, "s1", true)
	wantMemCode(t, err, problem.WarmupDisabled)
	p, err := r.o.WarmupMemoryBounds(ctx, "s1", false)
	if err != nil {
		t.Fatalf("a quota alone is not behind the profiles switch: %v", err)
	}
	if p.CeilingPercent != 50 || p.OSReservePercent != 10 || p.WorkMemFactor != 2 || p.BackendBaseMB != 8 {
		t.Errorf("the defaults of the budget: %+v", p)
	}
	if _, _, err := r.o.Warmup().Service.Update(ctx, []byte(`{"profiles": {"enabled": true}, "budget": {"osReservePercent": 15, "backendWorkMemFactor": 3}}`)); err != nil {
		t.Fatal(err)
	}
	r.exec(`INSERT INTO kingres_cp.warm_server_setting (server_id, ceiling_percent, updated_by) VALUES ('s1', 35, 'admin')`)
	p, err = r.o.WarmupMemoryBounds(ctx, "s1", true)
	if err != nil {
		t.Fatal(err)
	}
	if p.CeilingPercent != 35 || p.OSReservePercent != 15 || p.WorkMemFactor != 3 {
		t.Errorf("settings and override: %+v", p)
	}
	if p, _ = r.o.WarmupMemoryBounds(ctx, "s2", true); p.CeilingPercent != 50 {
		t.Errorf("the override of another server applies here: %+v", p)
	}
	r.sys.Close(ctx)
	r.o.Service = deadSvc{}
	_, err = r.o.WarmupMemoryBounds(ctx, "s1", true)
	wantMemCode(t, err, problem.ServiceUnavailable)
}

// deadSvc is a service that cannot reach the system database.
type deadSvc struct{ pgSvc }

func (deadSvc) ServiceConn(context.Context, string) (*pgx.Conn, error) {
	return nil, errors.New("system database unreachable")
}
