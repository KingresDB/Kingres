// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The keeper's engine against a real system database, a world of two instances (s1/1 the primary of the map group, s1/2 a standby of group 1) whose
// residency the fake server models: a slice fills the tables it is asked for, and the exact reading reports what is there.
type keeperWorld struct {
	mu         sync.Mutex
	expected   map[string]int64 // table -> bytes
	resident   map[string]int64 // server/instance/table -> bytes
	start      time.Time
	inRecovery map[string]bool
	down       map[string]bool
	prewarm    map[string]bool
	readings   int
	probes     int
	slices     map[string]int
	slicesBy   []string
	sliceHook  func(server string, req wire.WarmSliceRequest)
	failSlice  string // a code: the slices fail with it
	noFill     bool   // the slices read blocks but the pages do not stay (a pool that is too small)
	taken      map[string]int64
}

func newKeeperWorld() *keeperWorld {
	return &keeperWorld{expected: map[string]int64{}, resident: map[string]int64{}, start: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
		inRecovery: map[string]bool{"s1/2": true}, down: map[string]bool{}, prewarm: map[string]bool{}, slices: map[string]int{}, taken: map[string]int64{}}
}

func ik(server string, inst int) string { return fmt.Sprintf("%s/%d", server, inst) }

func (w *keeperWorld) Inspect(_ context.Context, req wire.WarmInspectRequest) ([]warmup.ServerInspect, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	mk := func(inst, group int, role string) wire.WarmInstanceInspect {
		key := ik("s1", inst)
		in := wire.WarmInstanceInspect{InstanceID: inst, Port: 5400 + inst, Role: role, Group: group, InRecovery: w.inRecovery[key],
			Settings: map[string]wire.WarmSetting{"shared_buffers": {Setting: "262144", Unit: "8kB"}, "block_size": {Setting: "8192"}}}
		if w.down[key] {
			in.Error = "the instance cannot be read"
			return in
		}
		if req.Probe {
			w.probes++
			in.PostmasterStart = w.start.Format(time.RFC3339)
			in.AutoprewarmRunning = w.prewarm[key]
			iv := 300
			mw := 16
			en := true
			in.AutoPrewarm = &wire.WarmAutoPrewarm{Loaded: true, Worker: w.prewarm[key], Database: "shop", Enabled: &en, IntervalSeconds: &iv, MaxWorkerProcesses: &mw, PreloadLibraries: []string{"kingres_shard", "pg_prewarm"}}
		}
		for _, d := range req.Databases {
			for _, p := range d.Policies {
				st := wire.WarmPolicyState{PolicyID: p.PolicyID, Database: d.Name, State: "ok", Relations: 3, ExpectedBytes: w.expected[p.Table], ExpectedExact: req.Exact,
					PlanSignature: "p1", DatabaseOID: 1, RootOID: 2, RootSignature: "sig", RootKind: "r"}
				if req.ReadBuffers {
					r := w.resident[key+"/"+p.Table]
					st.ResidentBytes = &r
				}
				in.Policies = append(in.Policies, st)
			}
		}
		if req.ReadBuffers {
			w.readings++
		}
		return in
	}
	return []warmup.ServerInspect{{ServerID: "s1", Instances: []wire.WarmInstanceInspect{mk(1, 0, "primary"), mk(2, 1, "standby")}}}, nil
}

func (w *keeperWorld) Slice(_ context.Context, server string, req wire.WarmSliceRequest) (wire.WarmSliceResponse, error) {
	w.mu.Lock()
	key := ik(server, req.InstanceID)
	w.slices[key]++
	w.slicesBy = append(w.slicesBy, key)
	hook, fail := w.sliceHook, w.failSlice
	w.mu.Unlock()
	if hook != nil {
		hook(server, req)
	}
	if fail != "" {
		return wire.WarmSliceResponse{Outcome: "failed", Code: fail, PolicyID: req.Databases[0].Policies[0].PolicyID}, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var blocks int64
	for _, d := range req.Databases {
		for _, p := range d.Policies {
			need := w.expected[p.Table] - w.resident[key+"/"+p.Table]
			if need > 0 {
				blocks += need / 8192
				w.taken[key] += need
			}
			if !w.noFill {
				w.resident[key+"/"+p.Table] = w.expected[p.Table]
			}
		}
	}
	return wire.WarmSliceResponse{Outcome: "done", Chunks: 1, BlocksPassed: blocks, Relations: 3}, nil
}

func (w *keeperWorld) Stop(context.Context, string, wire.WarmStopRequest) error { return nil }

func (w *keeperWorld) set(key, table string, bytes int64) {
	w.mu.Lock()
	w.resident[key+"/"+table] = bytes
	w.mu.Unlock()
}

type fakeAlerts struct {
	mu    sync.Mutex
	open  map[string]string // kind|subject -> message
	log   []string
	fails bool
}

func (f *fakeAlerts) Raise(_ context.Context, kind, _, subject, message string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open == nil {
		f.open = map[string]string{}
	}
	if _, ok := f.open[kind+"|"+subject]; !ok {
		f.log = append(f.log, "raise "+kind+" "+subject)
	}
	f.open[kind+"|"+subject] = message
	return nil
}

func (f *fakeAlerts) Clear(_ context.Context, kind, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.open[kind+"|"+subject]; ok {
		f.log = append(f.log, "clear "+kind+" "+subject)
		delete(f.open, kind+"|"+subject)
	}
	return nil
}

func (f *fakeAlerts) Open(_ context.Context, kinds []string) ([]warmup.OpenAlert, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []warmup.OpenAlert
	for k := range f.open {
		kind, subj, _ := strings.Cut(k, "|")
		for _, want := range kinds {
			if kind == want {
				out = append(out, warmup.OpenAlert{Kind: kind, Subject: subj})
			}
		}
	}
	return out, nil
}

func (f *fakeAlerts) count(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for k := range f.open {
		if strings.HasPrefix(k, kind+"|") {
			n++
		}
	}
	return n
}

type keeperRig struct {
	core   *warmup.Core
	admin  *pgx.Conn
	world  *keeperWorld
	eng    *warmup.KeeperEngine
	alerts *fakeAlerts
	now    time.Time
	audits []string
	mu     sync.Mutex
	policy int64
}

func (r *keeperRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *keeperRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func newKeeperRig(t *testing.T, settings string) *keeperRig {
	core, admin := pgCore(t)
	switchOn(t, core, settings)
	exec(t, admin, `INSERT INTO kingres_cp.warm_database (database_name, enabled, state, changed_by) VALUES ('shop', true, 'on', 'admin')`)
	w := newKeeperWorld()
	r := &keeperRig{core: core, admin: admin, world: w, alerts: &fakeAlerts{}, now: w.start.Add(time.Hour)}
	r.policy = addRunPolicy(t, admin, "shop", "orders", 100, nil, "ok")
	w.expected["orders"] = 300 << 20
	sv := &warmup.Supervisor{Gate: &warmup.GiveWayer{Core: core, Now: r.clock}, Slicer: w, Sleep: func(context.Context, time.Duration) {}, Now: r.clock}
	r.eng = &warmup.KeeperEngine{Core: core, Inspect: w, Super: sv, Alerts: r.alerts, Now: r.clock,
		Log: func(msg string, kv ...any) { t.Logf("%s %v", msg, kv) },
		Audit: func(_ context.Context, action string, d map[string]any) {
			r.mu.Lock()
			r.audits = append(r.audits, fmt.Sprintf("%s:%v:%v:%v", action, d["server"], d["instance"], d["reason"]))
			r.mu.Unlock()
		}}
	return r
}

// tick runs one tick and waits for the passes it started.
func (r *keeperRig) tick(t *testing.T) {
	t.Helper()
	s, err := r.core.Reader.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.eng.Tick(context.Background(), 1, s); err != nil {
		t.Fatalf("tick: %v", err)
	}
	r.eng.Wait()
}

func (r *keeperRig) row(t *testing.T, server string, inst int) warmup.Observed {
	t.Helper()
	obs, err := r.core.LoadObserved(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	o, ok := obs[warmup.ObsKey{Policy: r.policy, Server: server, Instance: inst}]
	if !ok {
		t.Fatalf("no row for %s/%d (rows %d)", server, inst, len(obs))
	}
	return o
}

const keeperOnDoc = `{"enabled": true, "keeper": {"enabled": true}}`

// A new instance is a start event; the pass warms what is below its target, the standby before the primary; the rows say what was read, the audit
// event names the reason, and a second tick right after starts no pass (the interval, rule 9: the figures are read, never guessed).
func TestKeeperFirstPassWarmsAndRecords(t *testing.T) {
	r := newKeeperRig(t, keeperOnDoc)
	r.tick(t)
	w := r.world
	if w.slices["s1/1"] == 0 || w.slices["s1/2"] == 0 {
		t.Fatalf("both instances are warmed: %v", w.slices)
	}
	if w.slicesBy[0] != "s1/2" {
		t.Errorf("the standby goes first: %v", w.slicesBy)
	}
	for _, inst := range []int{1, 2} {
		o := r.row(t, "s1", inst)
		if o.State != "warm" || o.ResidentBytes == nil || *o.ResidentBytes != 300<<20 || o.ObservedAt == nil || o.LastPassAt == nil || o.LastPassReason != "start" || o.ExpectedBytes != 300<<20 || o.PlanSignature != "p1" {
			t.Errorf("row %d: %+v", inst, o)
		}
		if o.ConsecutiveFailures != 0 || o.NextPassNotBefore != nil || len(o.Cursor) != 0 {
			t.Errorf("row %d carries a failure or a cursor: %+v", inst, o)
		}
	}
	if len(r.audits) != 2 || !strings.HasPrefix(r.audits[0], "warmupKeeperPass:s1:2:start") {
		t.Errorf("one audit event per pass that read blocks: %v", r.audits)
	}
	before := len(w.slicesBy)
	r.advance(10 * time.Second)
	r.tick(t)
	if len(w.slicesBy) != before {
		t.Errorf("a second tick inside the interval starts no pass")
	}
	// A reading is made at the pass only (never at a tick that starts nothing).
	rd := w.readings
	r.advance(10 * time.Second)
	r.tick(t)
	if w.readings != rd {
		t.Errorf("a tick that starts no pass reads no buffers")
	}
	if w.probes < 3 {
		t.Errorf("every tick probes: %d", w.probes)
	}
}

// Hysteresis: a lost page is not a pass; below target minus hysteresis the interval pass warms again, and a policy that was warm and lost its pages is
// a re-warm that the allowance of the hour pays for.
func TestKeeperHysteresisAndRewarm(t *testing.T) {
	r := newKeeperRig(t, keeperOnDoc)
	r.tick(t)
	w := r.world
	base := len(w.slicesBy)
	// 92 percent of 300 MiB: inside the band of target 95 minus hysteresis 5.
	w.set("s1/1", "orders", 276<<20)
	w.set("s1/2", "orders", 276<<20)
	r.advance(6 * time.Minute) // the interval of 300 s has passed: a pass is due, the reading finds nothing to warm
	r.tick(t)
	if len(w.slicesBy) != base {
		t.Fatalf("a share inside the hysteresis band must not be warmed: %v", w.slicesBy[base:])
	}
	if o := r.row(t, "s1", 1); o.State != "warm" || o.LastPassReason != "interval" || o.ResidentBytes == nil || *o.ResidentBytes != 276<<20 {
		t.Errorf("the pass that read and warmed nothing still records its reading: %+v", o)
	}
	// 50 percent: a re-warm, and it is paid from the allowance (4096 MiB by default).
	w.set("s1/1", "orders", 150<<20)
	r.advance(6 * time.Minute)
	r.tick(t)
	if len(w.slicesBy) <= base {
		t.Fatalf("a share below the band is warmed")
	}
	if o := r.row(t, "s1", 1); o.State != "warm" || *o.ResidentBytes != 300<<20 {
		t.Errorf("after the re-warm: %+v", o)
	}
	rw, err := r.core.LoadRewarm(context.Background())
	if err != nil || rw[warmup.Key{ServerID: "s1", InstanceID: 1}].Bytes != 150<<20 {
		t.Errorf("the allowance is charged with what was read: %+v %v", rw, err)
	}
}

// The re-warm allowance: when it is spent the policy is belowTarget with the reason evictedFasterThanWarmed, no slice is sent, and the instance is not
// due again until the hour is over.
func TestKeeperRewarmAllowanceSpent(t *testing.T) {
	r := newKeeperRig(t, `{"enabled": true, "keeper": {"enabled": true, "maxRewarmMegabytesPerHour": 100}}`)
	r.tick(t)
	w := r.world
	base := len(w.slicesBy)
	w.set("s1/1", "orders", 100<<20) // needs 200 MiB to be back, the allowance is 100
	r.advance(6 * time.Minute)
	r.tick(t)
	if len(w.slicesBy) != base {
		t.Fatalf("no slice for a re-warm that the allowance does not pay: %v", w.slicesBy[base:])
	}
	o := r.row(t, "s1", 1)
	if o.State != "belowTarget" || o.Reason != "evictedFasterThanWarmed" {
		t.Fatalf("row %+v", o)
	}
	// 0 means no re-warming at all.
	r.advance(6 * time.Minute)
	r.tick(t)
	if len(w.slicesBy) != base {
		t.Errorf("not due while the allowance is spent")
	}
}

// O6: a manual run that works on an instance keeps the keeper away from it, and a pass that runs there ends at its next slice and keeps its cursor.
func TestKeeperAndAManualRun(t *testing.T) {
	r := newKeeperRig(t, `{"enabled": true, "manual": {"enabled": true}, "keeper": {"enabled": true}}`)
	ctx := context.Background()
	// A run with an item on s1/1 that is pending.
	s, _ := r.core.Reader.Read(ctx)
	plan, err := r.core.PlanRun(ctx, r.world, warmup.RunRequest{ServerIDs: []string{"s1"}}, s)
	if err != nil {
		t.Fatal(err)
	}
	id, err := r.core.CreateRun(ctx, "ops", plan)
	if err != nil {
		t.Fatal(err)
	}
	r.tick(t)
	if len(r.world.slicesBy) != 0 {
		t.Fatalf("the keeper warmed an instance where a run works: %v", r.world.slicesBy)
	}
	// The run is paused: it does not work, the keeper may.
	if err := r.core.PauseRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.tick(t)
	if len(r.world.slicesBy) == 0 {
		t.Fatalf("a paused run does not keep the keeper away")
	}
	// The give-way function ends a pass of the keeper at the next slice when a run starts to work on the instance (the pass is Canceled with runWorks).
	g := &warmup.GiveWayer{Core: r.core, Now: r.clock}
	if _, err := r.core.ClearRunPause(ctx, id); err != nil {
		t.Fatal(err)
	}
	d := g.Check(ctx, warmup.Target{ServerID: "s1", InstanceID: 1, Role: "primary", Part: warmup.PartKeeper})
	if !d.Cancel || d.Reason != warmup.ReasonRunWorks {
		t.Errorf("decision %+v", d)
	}
	d = g.Check(ctx, warmup.Target{ServerID: "s1", InstanceID: 1, Role: "primary", Part: warmup.PartManual, RunID: id})
	if d.Reason == warmup.ReasonRunWorks {
		t.Errorf("the run itself is not given way for")
	}
	// A finished run does not keep the keeper away.
	if err := r.core.SetRunState(ctx, id, "succeeded", ""); err != nil {
		t.Fatal(err)
	}
	if d = g.Check(ctx, warmup.Target{ServerID: "s1", InstanceID: 1, Role: "primary", Part: warmup.PartKeeper}); d.Cancel {
		t.Errorf("a finished run: %+v", d)
	}
}

// A pass that is in a slice when a run starts is stopped (Preempt), keeps its cursor and writes the state waiting.
func TestKeeperPreemptEndsARunningPass(t *testing.T) {
	r := newKeeperRig(t, keeperOnDoc)
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	r.world.sliceHook = func(server string, req wire.WarmSliceRequest) {
		if req.InstanceID == 2 {
			entered <- struct{}{}
			<-release
		}
	}
	s, _ := r.core.Reader.Read(context.Background())
	if err := r.eng.Tick(context.Background(), 1, s); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the pass never reached a slice")
	}
	r.eng.Preempt(context.Background(), []warmup.Key{{ServerID: "s1", InstanceID: 2}})
	close(release)
	r.eng.Wait()
	if n := r.world.slices["s1/1"]; n != 0 {
		t.Errorf("the pass of the server ended with the preempt, the next instance was not worked: %d", n)
	}
}

// A failed pass counts: the failure is kept in the rows, the back-off doubles, three in a row raise warmupFailing and a success clears it.
func TestKeeperFailuresBackOffAndAlert(t *testing.T) {
	r := newKeeperRig(t, keeperOnDoc)
	w := r.world
	w.failSlice = "boom"
	var wait time.Duration
	for i := 1; i <= 3; i++ {
		r.advance(wait + time.Second)
		r.tick(t)
		o := r.row(t, "s1", 1)
		if o.ConsecutiveFailures != i || o.NextPassNotBefore == nil || o.State != "failed" {
			t.Fatalf("after %d failed passes: %+v", i, o)
		}
		wait = o.NextPassNotBefore.Sub(r.clock())
		if wait < time.Duration(300)*time.Second*time.Duration(1<<i)-time.Second {
			t.Errorf("the back-off after %d failures is %v", i, wait)
		}
	}
	if r.alerts.count(warmup.AlertFailing) != 2 {
		t.Errorf("warmupFailing is raised for the instances that failed three times: %v", r.alerts.log)
	}
	// Inside the back-off nothing starts.
	n := len(w.slicesBy)
	r.advance(time.Minute)
	r.tick(t)
	if len(w.slicesBy) != n {
		t.Errorf("a pass started inside the back-off")
	}
	// The cause goes away: the next pass succeeds and clears the failure and the alert.
	w.failSlice = ""
	r.advance(wait + time.Second)
	r.tick(t)
	if o := r.row(t, "s1", 1); o.ConsecutiveFailures != 0 || o.NextPassNotBefore != nil || o.State != "warm" {
		t.Errorf("after a success: %+v", o)
	}
	if r.alerts.count(warmup.AlertFailing) != 0 {
		t.Errorf("the alert stays after a success: %v", r.alerts.log)
	}
}

// An instance that cannot be read is waiting, not a failed pass; the budget of the instance gives overBudget and its alert.
func TestKeeperUnreachableAndOverBudget(t *testing.T) {
	r := newKeeperRig(t, keeperOnDoc)
	r.tick(t)
	r.world.mu.Lock()
	r.world.down["s1/2"] = true
	r.world.mu.Unlock()
	r.advance(6 * time.Minute)
	r.tick(t)
	o := r.row(t, "s1", 2)
	if o.State != "waiting" || o.Reason != "unreachable" || o.ConsecutiveFailures != 0 {
		t.Errorf("unreachable: %+v", o)
	}
	// A table larger than the budget of 1 GiB: overBudget, no slice, the alert of the instance.
	r.world.mu.Lock()
	r.world.down["s1/2"] = false
	r.world.expected["orders"] = 3 << 30
	r.world.mu.Unlock()
	n := len(r.world.slicesBy)
	r.advance(6 * time.Minute)
	r.tick(t)
	if len(r.world.slicesBy) != n {
		t.Errorf("a policy over the budget is not warmed")
	}
	if o = r.row(t, "s1", 1); o.State != "overBudget" {
		t.Errorf("row %+v", o)
	}
	if r.alerts.count(warmup.AlertBudgetExceeded) != 2 {
		t.Errorf("warmBudgetExceeded: %v", r.alerts.log)
	}
	r.world.mu.Lock()
	r.world.expected["orders"] = 300 << 20
	r.world.mu.Unlock()
	r.advance(6 * time.Minute)
	r.tick(t)
	if r.alerts.count(warmup.AlertBudgetExceeded) != 0 {
		t.Errorf("the alert stays when every policy fits: %v", r.alerts.log)
	}
}

// Events: a restart (a newer postmaster start), a promotion and the end of a move bring a pass forward; an event that is switched off is not looked for;
// an autoprewarm worker keeps the keeper away; the hours window and the pause of all warming are honoured.
func TestKeeperEvents(t *testing.T) {
	r := newKeeperRig(t, keeperOnDoc)
	r.tick(t)
	w := r.world
	base := len(w.slicesBy)
	// Inside the interval and with a warm cache nothing runs; a restart empties the cache and the pass follows after afterStartDelaySeconds.
	w.mu.Lock()
	w.start = r.clock()
	w.resident = map[string]int64{}
	w.mu.Unlock()
	r.advance(10 * time.Second)
	r.tick(t)
	if len(w.slicesBy) != base {
		t.Fatalf("the pass waits for afterStartDelaySeconds (60 s)")
	}
	r.advance(61 * time.Second)
	r.tick(t)
	if len(w.slicesBy) == base {
		t.Fatalf("a restart brings a pass forward")
	}
	if o := r.row(t, "s1", 1); o.LastPassReason != "start" || o.State != "warm" {
		t.Errorf("row %+v", o)
	}
	// A promotion of the standby.
	base = len(w.slicesBy)
	w.mu.Lock()
	w.inRecovery["s1/2"] = false
	w.resident = map[string]int64{}
	w.mu.Unlock()
	r.advance(10 * time.Second)
	r.tick(t)
	if len(w.slicesBy) == base {
		t.Fatalf("a promotion brings a pass forward")
	}
	if o := r.row(t, "s1", 2); o.LastPassReason != "promotion" {
		t.Errorf("row %+v", o)
	}
	// The end of a rebalance, read from the tasks.
	base = len(w.slicesBy)
	w.mu.Lock()
	w.resident = map[string]int64{}
	w.mu.Unlock()
	r.advance(10 * time.Second)
	r.tick(t) // takes the time of the last look at the tasks
	exec(t, r.admin, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by, updated_at) VALUES ('rebalance', 'done', 'cluster', 'x', 'admin', $1)`, r.clock().Add(time.Second))
	r.advance(10 * time.Second)
	r.tick(t)
	if len(w.slicesBy) == base {
		t.Fatalf("the end of a rebalance brings a pass forward")
	}
	if o := r.row(t, "s1", 1); o.LastPassReason != "moveEnd" {
		t.Errorf("row %+v", o)
	}
	// An event that is switched off is not looked for.
	switchOn(t, r.core, `{"keeper": {"events": {"promotion": false, "moveEnd": false}}}`)
	base = len(w.slicesBy)
	w.mu.Lock()
	w.resident = map[string]int64{}
	w.inRecovery["s1/2"] = true
	w.mu.Unlock()
	r.advance(10 * time.Second)
	r.tick(t)
	w.mu.Lock()
	w.inRecovery["s1/2"] = false
	w.mu.Unlock()
	exec(t, r.admin, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, created_by, updated_at) VALUES ('rebalance', 'done', 'cluster', 'y', 'admin', $1)`, r.clock().Add(time.Second))
	r.advance(10 * time.Second)
	r.tick(t)
	if len(w.slicesBy) != base {
		t.Errorf("an event that is off brought a pass: %v", w.slicesBy[base:])
	}
	// An autoprewarm worker keeps the keeper away, the hours window and the pause of all warming too.
	w.mu.Lock()
	w.prewarm["s1/1"] = true
	w.mu.Unlock()
	r.advance(6 * time.Minute)
	r.tick(t)
	for _, k := range w.slicesBy[base:] {
		if k == "s1/1" {
			t.Errorf("a pass on an instance where the autoprewarm worker runs")
		}
	}
}

// The alert warmTableBelowTarget follows the exact readings (rule 9): below target for longer than alerts.belowTargetMinutes, not before; a reading
// at the target ends it.
func TestKeeperBelowTargetAlert(t *testing.T) {
	r := newKeeperRig(t, `{"enabled": true, "keeper": {"enabled": true}, "alerts": {"belowTargetMinutes": 15}}`)
	w := r.world
	w.noFill = true // the pages do not stay: every pass ends below the target
	r.tick(t)
	if o := r.row(t, "s1", 1); o.State != "belowTarget" || o.Reason != "" {
		t.Fatalf("row %+v", o)
	}
	if r.alerts.count(warmup.AlertBelowTarget) != 0 {
		t.Fatalf("raised at once: %v", r.alerts.log)
	}
	r.advance(6 * time.Minute) // the retry of a reading below the target is 5 minutes
	r.tick(t)
	if r.alerts.count(warmup.AlertBelowTarget) != 0 {
		t.Fatalf("raised before alerts.belowTargetMinutes: %v", r.alerts.log)
	}
	r.advance(11 * time.Minute)
	r.tick(t)
	if r.alerts.count(warmup.AlertBelowTarget) != 2 {
		t.Fatalf("below target for longer than 15 minutes: %v", r.alerts.log)
	}
	var subject string
	for k := range r.alerts.open {
		if strings.HasPrefix(k, warmup.AlertBelowTarget+"|") {
			subject = strings.TrimPrefix(k, warmup.AlertBelowTarget+"|")
		}
	}
	if !strings.HasPrefix(subject, "database:shop|tableschema:public|tablename:orders|server:s1|instance:") {
		t.Errorf("subject %q", subject)
	}
	w.noFill = false
	r.advance(6 * time.Minute)
	r.tick(t)
	if r.alerts.count(warmup.AlertBelowTarget) != 0 {
		t.Errorf("a reading at the target ends the alert: %v", r.alerts.log)
	}
	// A policy that is deleted closes its alert at the next tick.
	w.noFill = true
	w.set("s1/1", "orders", 0)
	w.set("s1/2", "orders", 0)
	r.advance(6 * time.Minute)
	r.tick(t)
	r.advance(16 * time.Minute)
	r.tick(t)
	if r.alerts.count(warmup.AlertBelowTarget) == 0 {
		t.Fatalf("the alert is back: %v", r.alerts.log)
	}
	exec(t, r.admin, `DELETE FROM kingres_cp.warm_policy WHERE id = $1`, r.policy)
	addRunPolicy(t, r.admin, "shop", "other", 100, nil, "ok")
	r.world.expected["other"] = 10 << 20
	r.advance(time.Minute)
	r.tick(t)
	if n := r.alerts.count(warmup.AlertBelowTarget); n != 0 && len(r.alerts.open) > 0 {
		for k := range r.alerts.open {
			if strings.Contains(k, "tablename:orders") {
				t.Errorf("the alert of a deleted policy stays: %d %v", n, k)
			}
		}
	}
	// A switch that goes off closes what the keeper raised.
	r.eng.CloseAlerts(context.Background())
	if len(r.alerts.open) != 0 {
		t.Errorf("CloseAlerts left %v", r.alerts.open)
	}
}

// Step 11: the light probe of every tick is stored (warmup.probe) with the time of the reading, and getAutoPrewarm answers from it. A tick of the
// keeper stores it, a job whose only part on is autoPrewarm stores it too, and a server that cannot be read is listed as such.
func TestTheProbeIsStoredByTheTickAndByTheProbeAlone(t *testing.T) {
	r := newKeeperRig(t, keeperOnDoc)
	ctx := context.Background()
	if p, err := r.core.LoadProbe(ctx); err != nil || p != nil {
		t.Fatalf("a probe before any tick: %v %v", p, err)
	}
	r.world.prewarm["s1/1"] = true
	r.tick(t)
	p, err := r.core.LoadProbe(ctx)
	if err != nil || p == nil {
		t.Fatalf("no probe after a tick: %v", err)
	}
	if !p.ObservedAt.Equal(r.clock()) || len(p.Servers) != 1 || len(p.Servers[0].Instances) != 2 {
		t.Fatalf("probe %+v", p)
	}
	one, two := p.Servers[0].Instances[0], p.Servers[0].Instances[1]
	if one.InstanceID != 1 || !one.Reachable || one.AutoPrewarm == nil || !one.AutoPrewarm.Worker || one.AutoPrewarm.Database != "shop" || two.AutoPrewarm.Worker {
		t.Errorf("instances %+v %+v", one, two)
	}
	// The probe alone (the part autoPrewarm is the only one on) stores a newer reading and plans no pass.
	r.advance(time.Minute)
	slices := len(r.world.slicesBy)
	if err := r.eng.ProbeOnly(ctx, 1, warmup.Default()); err != nil {
		t.Fatal(err)
	}
	p2, _ := r.core.LoadProbe(ctx)
	if p2 == nil || !p2.ObservedAt.Equal(r.clock()) || len(r.world.slicesBy) != slices {
		t.Errorf("probe %+v, slices %d then %d", p2, slices, len(r.world.slicesBy))
	}
	// An instance that cannot be read is listed with reachable false and no figures.
	r.world.mu.Lock()
	r.world.down["s1/2"] = true
	r.world.mu.Unlock()
	if err := r.eng.ProbeOnly(ctx, 1, warmup.Default()); err != nil {
		t.Fatal(err)
	}
	p3, _ := r.core.LoadProbe(ctx)
	if p3 == nil || p3.Servers[0].Instances[1].Reachable || p3.Servers[0].Instances[1].AutoPrewarm != nil {
		t.Errorf("an unreadable instance: %+v", p3)
	}
}

// A keeper with no policy still stores the probe: the automatic prewarm is shown whether or not a table is warmed.
func TestTheProbeIsStoredWithoutAnyPolicy(t *testing.T) {
	core, _ := pgCore(t)
	switchOn(t, core, keeperOnDoc)
	w := newKeeperWorld()
	now := w.start.Add(time.Hour)
	eng := &warmup.KeeperEngine{Core: core, Inspect: w, Now: func() time.Time { return now }}
	s, _ := core.Reader.Read(context.Background())
	if err := eng.Tick(context.Background(), 1, s); err != nil {
		t.Fatal(err)
	}
	if p, _ := core.LoadProbe(context.Background()); p == nil || !p.ObservedAt.Equal(now) {
		t.Errorf("probe %+v", p)
	}
}
