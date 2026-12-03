// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fake is a Cluster that records every call and answers from tables the tests fill. It stands for the helpers and the instances of the servers.
type fake struct {
	// onStatus is called once, at the first read of the state of an install key, before the answer (a test cancels the run there).
	onStatus func(s Server)
	mu       sync.Mutex
	log      []string
	// noInput counts the steps that were given a context without the input of the run.
	noInput int

	checks     []Check
	preErr     error
	verifyErrs map[string][]error // server -> errors for the next calls
	installErr map[string][]error
	statusErr  []error
	// after the install was sent (the key has a state): the next reads fail like a transport error (the helper does not answer while the package replaces it), or answer
	// that the helper has no record of the key (it restarted), this many times.
	statusErrAfterInstall, unknownAfterInstall int
	// states of the install keys; Install sets "done" unless installEnds says otherwise (by server id).
	state map[string]string
	// flipAfter: a key that is running becomes done after that many reads of its status.
	flipAfter  map[string]int
	reads      map[string]int
	installEnd map[string]string
	// breaksOnInstall: the call returns a transport error although the helper goes on (the leader's own server).
	breaksOnInstall map[string]bool
	// health is a queue per server; the last entry repeats.
	health  map[string][]Health
	sysdb   int
	migErr  error
	extErrs []error
	// finalErrs are the answers of the first final checks, one each; the single finalErr is the answer after them.
	finalErrs []error
	display   bool
	finalErr,
	routingErr error
	leader     string // the server of the manager leader now; leaderAfter changes it after n asks
	mixed      bool
	pause      bool
	observeErr map[string]error
	target     string
}

func newFake(servers ...string) *fake {
	f := &fake{verifyErrs: map[string][]error{}, installErr: map[string][]error{}, state: map[string]string{}, installEnd: map[string]string{},
		breaksOnInstall: map[string]bool{}, health: map[string][]Health{}, sysdb: 61}
	for _, s := range servers {
		f.health[s] = []Health{ready()}
	}
	return f
}

func ready() Health {
	return Health{Reachable: true, InstancesRunning: true, VersionIsTarget: true, StandbysInSync: true, LeasesHeld: true}
}

func (f *fake) rec(format string, a ...any) {
	f.mu.Lock()
	f.log = append(f.log, fmt.Sprintf(format, a...))
	f.mu.Unlock()
}

func (f *fake) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

// count is the number of calls whose text starts with prefix.
func (f *fake) count(prefix string) int {
	n := 0
	for _, c := range f.calls() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fake) index(prefix string) int {
	for i, c := range f.calls() {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func (f *fake) lastIndex(prefix string) int {
	at := -1
	for i, c := range f.calls() {
		if strings.HasPrefix(c, prefix) {
			at = i
		}
	}
	return at
}

func pop(q map[string][]error, k string) error {
	if len(q[k]) == 0 {
		return nil
	}
	e := q[k][0]
	q[k] = q[k][1:]
	return e
}

func (f *fake) Preflight(_ context.Context, in Input) ([]Check, error) {
	f.rec("Preflight %s", in.Version)
	if f.preErr != nil {
		return nil, f.preErr
	}
	if f.checks == nil {
		return []Check{{ID: "P1", Status: CheckOK, Reason: "fine"}, {ID: "P11", Status: CheckWarning, Reason: "confirm the backup"}}, nil
	}
	return f.checks, nil
}

func (f *fake) RecordStart(_ context.Context, id int64, _ Input) error {
	f.rec("RecordStart %d", id)
	return nil
}

func (f *fake) Verify(_ context.Context, s Server) error {
	f.mu.Lock()
	err := pop(f.verifyErrs, s.ID)
	f.mu.Unlock()
	f.rec("Verify %s", s.ID)
	return err
}

func (f *fake) RestorePoint(context.Context) error { f.rec("RestorePoint"); return nil }

func (f *fake) SwitchRoutingOff(_ context.Context, in Input) error {
	f.rec("RoutingOff gap=%v", in.AcceptVisibilityGap)
	return f.routingErr
}

func (f *fake) InstallStatus(_ context.Context, s Server, key string) (string, error) {
	if h := f.onStatus; h != nil {
		f.onStatus = nil
		h(s)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "Status "+s.ID)
	if len(f.statusErr) > 0 {
		e := f.statusErr[0]
		f.statusErr = f.statusErr[1:]
		return "", e
	}
	if f.state[key] != "" {
		if f.statusErrAfterInstall > 0 {
			f.statusErrAfterInstall--
			return "", fmt.Errorf("the helper of server %s does not answer", s.ID)
		}
		if f.unknownAfterInstall > 0 {
			f.unknownAfterInstall--
			return InstallUnknown, nil
		}
	}
	if f.state[key] == InstallRunning && f.flipAfter[key] > 0 {
		if f.reads == nil {
			f.reads = map[string]int{}
		}
		if f.reads[key]++; f.reads[key] >= f.flipAfter[key] {
			f.state[key] = InstallDone
		}
	}
	return f.state[key], nil
}

func (f *fake) MarkMixed(_ context.Context, target string) error {
	f.rec("MarkMixed %s", target)
	f.mu.Lock()
	f.mixed, f.target = true, target
	f.mu.Unlock()
	return nil
}

func (f *fake) Install(_ context.Context, s Server, key string) error {
	f.mu.Lock()
	err := pop(f.installErr, s.ID)
	if err == nil {
		end := "done"
		if e, ok := f.installEnd[s.ID]; ok {
			end = e
		}
		f.state[key] = end
		if f.breaksOnInstall[s.ID] {
			err = fmt.Errorf("connection closed: the kingresd of server %s was restarted by the package", s.ID)
		}
	}
	f.log = append(f.log, "Install "+s.ID)
	f.mu.Unlock()
	return err
}

func (f *fake) Observe(_ context.Context, s Server) (Health, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "Observe "+s.ID)
	if err := f.observeErr[s.ID]; err != nil {
		return Health{}, err
	}
	q := f.health[s.ID]
	if len(q) == 0 {
		return ready(), nil
	}
	h := q[0]
	if len(q) > 1 {
		f.health[s.ID] = q[1:]
	}
	return h, nil
}

func (f *fake) PauseRequested(ctx context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if in, ok := InputFrom(ctx); !ok || in.Version == "" {
		f.noInput++
	}
	return f.pause, nil
}

func (f *fake) ClearPauseRequest(context.Context) error {
	f.mu.Lock()
	f.pause = false
	f.log = append(f.log, "ClearPause")
	f.mu.Unlock()
	return nil
}

func (f *fake) LeaderServer(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "Leader")
	return f.leader, nil
}

func (f *fake) MigrateSystem(context.Context) (int, error) {
	f.rec("Migrate")
	return f.sysdb, f.migErr
}

func (f *fake) UpdateExtensions(context.Context, Input) error {
	f.rec("UpdateExtensions")
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.extErrs) > 0 {
		e := f.extErrs[0]
		f.extErrs = f.extErrs[1:]
		return e
	}
	return nil
}

func (f *fake) RestoreRouting(context.Context) error    { f.rec("RoutingBack"); return nil }
func (f *fake) RestoreVisibility(context.Context) error { f.rec("Visibility"); return nil }
func (f *fake) PrimariesDisplaced(context.Context) (bool, error) {
	f.rec("Displaced")
	return f.display, nil
}
func (f *fake) RestorePrimaries(context.Context) error { f.rec("RestorePrimaries"); return nil }
func (f *fake) FinalCheck(context.Context, Input) error {
	f.rec("FinalCheck")
	if len(f.finalErrs) > 0 {
		e := f.finalErrs[0]
		f.finalErrs = f.finalErrs[1:]
		return e
	}
	return f.finalErr
}
func (f *fake) ClearMixed(context.Context) error {
	f.rec("ClearMixed")
	f.mu.Lock()
	f.mixed = false
	f.mu.Unlock()
	return nil
}
func (f *fake) CleanStore(context.Context) error { f.rec("CleanStore"); return nil }

// fclock is a clock whose Sleep moves it.
type fclock struct {
	mu     sync.Mutex
	t      time.Time
	sleeps []time.Duration
}

func newFClock() *fclock { return &fclock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)} }

func (c *fclock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fclock) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.sleeps = append(c.sleeps, d)
	c.mu.Unlock()
	return nil
}
func (c *fclock) Clock() Clock { return Clock{Now: c.Now, Sleep: c.Sleep} }

// rig is an engine over a memory store with the definition of the kind and a fake cluster.
type rig struct {
	t      *testing.T
	f      *fake
	clk    *fclock
	engClk *fclock
	st     *task.MemStore
	eng    *task.Engine
	in     Input
	ctx    context.Context
	task   task.Task
}

func servers3() []Server {
	return []Server{
		{ID: "10.0.0.1", Platform: "deb-amd64", Files: []string{"kingres-pg18_0.3.0_amd64.deb"}},
		{ID: "10.0.0.2", Platform: "deb-amd64", Files: []string{"kingres-pg18_0.3.0_amd64.deb"}},
		{ID: "10.0.0.3", Platform: "deb-amd64", Files: []string{"kingres-pg18_0.3.0_amd64.deb"}},
	}
}

func newRig(t *testing.T, f *fake, mod func(*Input)) *rig {
	t.Helper()
	in := Input{Version: "0.3.0", Servers: servers3(), SysdbVersion: 61}
	if mod != nil {
		mod(&in)
	}
	clk := newFClock()
	engClk := newFClock() // the engine's own clock stands still: a step that sleeps for minutes must not lose its lease
	st := task.NewMemStoreClock(engClk.Now)
	def := Definition(Deps{Cluster: f, Clock: clk.Clock(), Timing: DefaultTiming()})
	eng, err := task.NewEngine(st, []task.Definition{def}, task.Options{Holder: "A", Lease: 30 * time.Second, Now: engClk.Now, StoreTries: 1, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, f: f, clk: clk, engClk: engClk, st: st, eng: eng, in: in, ctx: context.Background()}
	tk, err := eng.Submit(r.ctx, Kind, task.Subject{Type: SubjectType, ID: SubjectID}, in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	r.task = tk
	return r
}

// run runs the task until it ends or pauses and returns it as the store has it. A wait of the run ends its step with task.Later (the loop of the engine is free meanwhile): this
// advances the clock of the run by one poll, the clock of the engine by a minute (the shortened lease runs out) and claims the task again, as the polling loop of the engine does.
func (r *rig) run() task.Task {
	r.t.Helper()
	for i := 0; i < 20000; i++ {
		if _, err := r.eng.RunOnce(r.ctx); err != nil {
			r.t.Fatal(err)
		}
		got := r.get()
		if got.State != task.Running && got.State != task.Pending {
			return got
		}
		_ = r.clk.Sleep(r.ctx, DefaultTiming().Poll)
		_ = r.engClk.Sleep(r.ctx, time.Minute)
	}
	r.t.Fatal("the run did not end")
	return r.get()
}

func (r *rig) get() task.Task {
	r.t.Helper()
	got, err := r.eng.Get(r.ctx, r.task.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *rig) resume() {
	r.t.Helper()
	if err := r.eng.Resume(r.ctx, r.task.ID); err != nil {
		r.t.Fatal(err)
	}
}
