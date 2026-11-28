// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

const testDB = "shop"

// rig is a Service on the Fake extension, a memory store, a fake clock and a real task engine on the memory task store. Sleeping advances the clock and the
// fake nodes together, so the waits of the steps take no time.
type rig struct {
	t     *testing.T
	fake  *Fake
	store *MemStore
	clk   *clock.Fake
	svc   *Service
	eng   *task.Engine
	set   Settings

	mu      sync.Mutex
	audits  []audit.Event
	running map[string]int64
	// onSleep, when set, runs after every sleep with the time slept so far (tests that change the cluster while a step waits).
	onSleep func(total time.Duration)
	slept   time.Duration
}

func newRig(t *testing.T, nodes ...Node) *rig {
	t.Helper()
	if len(nodes) == 0 {
		nodes = ThreeGroups()
	}
	r := &rig{t: t, fake: NewFake(nodes...), store: NewMemStore(), clk: clock.NewFake(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)), set: Defaults(), running: map[string]int64{}}
	cfg := Config{
		Ext: r.fake, Topology: r.fake, Store: r.store, Clock: r.clk,
		Settings: func(context.Context) (Settings, error) { return r.set, nil },
		StartTask: func(ctx context.Context, kind, st, sid string, in any, actor string) (task.Task, error) {
			tk, err := r.eng.Submit(ctx, kind, task.Subject{Type: st, ID: sid}, in, actor)
			if err == nil {
				r.mu.Lock()
				r.running[sid] = tk.ID
				r.mu.Unlock()
			}
			return tk, err
		},
		TaskOf: func(_ context.Context, db string) (int64, bool, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			id, ok := r.running[db]
			return id, ok, nil
		},
		Audit: func(_ context.Context, e audit.Event) {
			r.mu.Lock()
			r.audits = append(r.audits, e)
			r.mu.Unlock()
		},
		Log: slog.New(slog.DiscardHandler),
		Sleep: func(_ context.Context, d time.Duration) error {
			r.clk.Advance(d)
			r.fake.Advance(d)
			r.slept += d
			if r.onSleep != nil {
				r.onSleep(r.slept)
			}
			return nil
		},
	}
	r.svc = New(cfg)
	eng, err := task.NewEngine(task.NewMemStore(), r.svc.Definitions(), task.Options{Holder: "test", Lease: time.Minute, Logger: slog.New(slog.DiscardHandler), Poll: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	r.eng = eng
	return r
}

// steady puts the cluster in the state of a database that has been in mode with everything ready for readyAge: the store, every node's database state and the
// instance settings agree, version 1 of the cluster state is acknowledged.
func (r *rig) steady(db string, mode Mode, readyAge time.Duration) {
	r.t.Helper()
	action := actionFor(mode)
	hash := SettingsHash(MinVersion, mode.Recording(), r.set.DtxWindow, r.set.Slop, r.set.MemberRetention, action)
	if err := r.store.Put(context.Background(), DBState{Database: db, Mode: mode, Scope: ScopeAutocommit, ClusterReady: mode.Recording(), CatalogVersion: 1, ExpectedHash: hash}); err != nil {
		r.t.Fatal(err)
	}
	r.fake.All(func(n *FakeNode) {
		n.Action = action
		d := n.db(db)
		d.Mode, d.Scope = mode, ScopeAutocommit
		d.GroupReady, d.ReadyAge = mode.Recording(), readyAge
		d.ClusterReady, d.ExpectedHash, d.CatalogVersion = mode.Recording(), hash, 1
	})
}

// run runs the task of the request to its end and returns it.
func (r *rig) run(tk task.Task) task.Task {
	r.t.Helper()
	err := r.eng.RunNow(context.Background(), tk.ID, nil)
	if err != nil {
		r.t.Fatalf("running the task: %v", err)
	}
	r.mu.Lock()
	for db, id := range r.running {
		if id == tk.ID {
			delete(r.running, db)
		}
	}
	r.mu.Unlock()
	got, err := r.eng.Get(context.Background(), tk.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

// set requests a change and runs the task; the first result is the refusal of the request (the task is then zero).
func (r *rig) change(db string, mode Mode, scope string) (task.Task, error) {
	r.t.Helper()
	req := api.SetAtomicVisibilityRequest{Mode: string(mode)}
	if scope != "" {
		req.Scope = &scope
	}
	tk, err := r.svc.RequestSet(context.Background(), "alice", db, req)
	if err != nil {
		return task.Task{}, err
	}
	return r.run(tk), nil
}

func (r *rig) mustSucceed(tk task.Task, err error) task.Task {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("the request was refused: %v", err)
	}
	if tk.State != task.Done {
		code, msg := "", ""
		if tk.Error != nil {
			code, msg = tk.Error.Code, tk.Error.Message
		}
		r.t.Fatalf("the task ended %s (%s: %s), steps %v", tk.State, code, msg, tk.Steps)
	}
	return tk
}

func (r *rig) mustFail(tk task.Task, err error, code string) task.Task {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("the request was refused (%v), the task should have started and failed with %s", err, code)
	}
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != code {
		r.t.Fatalf("the task ended %s %+v, want failed with %s", tk.State, tk.Error, code)
	}
	return tk
}

func (r *rig) state(db string) DBState {
	r.t.Helper()
	st, err := r.store.Get(context.Background(), db)
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

func (r *rig) auditActions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, e := range r.audits {
		out = append(out, e.Action)
	}
	return out
}

// firstCall returns the index of the first call that matches, -1 when none.
func firstCall(calls []Call, match func(Call) bool) int {
	for i, c := range calls {
		if match(c) {
			return i
		}
	}
	return -1
}

func method(m string) func(Call) bool { return func(c Call) bool { return c.Method == m } }

func methodArg(m, arg string) func(Call) bool {
	return func(c Call) bool { return c.Method == m && c.Arg == arg }
}

// refusalCode returns the code of the problem of a refused request ("" when err is nil or not a problem).
func refusalCode(err error) string {
	var p *problem.Problem
	if errors.As(err, &p) {
		return string(p.Code)
	}
	return ""
}

// failed returns a function that checks that the request started a task and the task failed with the code; it takes the two results of change.
func (r *rig) failed(code string) func(task.Task, error) task.Task {
	return func(tk task.Task, err error) task.Task { r.t.Helper(); return r.mustFail(tk, err, code) }
}
