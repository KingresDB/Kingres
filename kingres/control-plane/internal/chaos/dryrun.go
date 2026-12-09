// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

// The dry run is the whole chain of a chaos run (schedule generator, scheduler
// with its nemeses, open-loop clients, history, checker) against a simulated
// world: an in-memory register store, a clock that runs faster than real time,
// and nemeses that only switch the store off and on. It starts no process,
// opens no network connection and writes no file, so it runs in a unit test, on
// any machine. It proves that the parts fit together and that the checker
// catches a store that serves old values; it proves nothing about the product.

// DryRunConfig describes a dry run.
type DryRunConfig struct {
	Seed uint64
	// VirtualMs is the length of the schedule in simulated milliseconds.
	VirtualMs int64
	// Scale is the number of simulated milliseconds per real millisecond.
	Scale  float64
	Groups int
	// Mutant makes the store serve old values after its third write, a fault
	// that the checker must report.
	Mutant bool
}

// DefaultDryRun is a ten minute simulated run that takes about two seconds.
func DefaultDryRun(seed uint64) DryRunConfig {
	return DryRunConfig{Seed: seed, VirtualMs: 10 * 60 * 1000, Scale: 300, Groups: 3}
}

// DryRunResult is what a dry run produced.
type DryRunResult struct {
	Schedule *Schedule
	Record   *RunRecord
	History  *History
	Check    *Result
	// Outages is the number of simulated faults that took the store away.
	Outages int
	// Ops counts the recorded operations by type.
	Ops map[OpType]int
}

type simStore struct {
	mu     sync.Mutex
	m      map[string]int64
	prev   map[string]int64
	down   atomic.Int64 // faults that currently take the store away
	writes atomic.Int64
	mutant bool
}

type simConn struct{ s *simStore }

func (c simConn) Read(ctx context.Context, key string) (int64, error) {
	if c.s.down.Load() > 0 {
		return 0, io.ErrUnexpectedEOF
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.s.mutant && c.s.writes.Load() > 3 {
		return c.s.prev[key], nil
	}
	return c.s.m[key], nil
}

func (c simConn) Write(ctx context.Context, key string, v int64) error {
	if c.s.down.Load() > 0 {
		return io.ErrUnexpectedEOF
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	n := c.s.writes.Add(1)
	c.s.prev[key] = c.s.m[key]
	c.s.m[key] = v
	if n%11 == 0 {
		return io.ErrUnexpectedEOF // applied, the answer is lost: an indeterminate result
	}
	return nil
}

func (simConn) Close() error { return nil }

func (s *simStore) dial(context.Context) (Conn, error) {
	if s.down.Load() > 0 {
		return nil, errors.New("connection refused")
	}
	return simConn{s}, nil
}

// simEnv is a scaled real-time clock with an always stable topology.
type simEnv struct {
	start  time.Time
	scale  float64
	groups int
}

func (e *simEnv) NowMs() int64 { return int64(float64(time.Since(e.start).Milliseconds()) * e.scale) }

func (e *simEnv) SleepUntil(ctx context.Context, atMs int64) error {
	wait := time.Duration(float64(atMs-e.NowMs())/e.scale) * time.Millisecond
	if wait > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	return ctx.Err()
}

func (e *simEnv) Observe() Observation {
	o := Observation{AtMs: e.NowMs(), MajorityReachable: true, Stable: true, Durability: "sync"}
	for g := 0; g < e.groups; g++ {
		o.Groups = append(o.Groups, GroupObs{Group: g, Primary: fmt.Sprintf("sim-%d", g), StreamingSync: 1})
	}
	return o
}

func (e *simEnv) Resolve(sel Selector, group int) (Target, error) {
	return Target{Name: fmt.Sprintf("sim-%s-g%d", sel, group)}, nil
}
func (e *simEnv) Signals(int64, int64, int) []Signal { return nil }
func (e *simEnv) WaitTrigger(ctx context.Context, tr Trigger) (int64, error) {
	return e.NowMs(), nil
}

// simNemesis switches the store off while the fault is applied, except for a
// clock offset, which must change nothing (design 12.4, N8).
type simNemesis struct {
	store   *simStore
	outage  bool
	applied atomic.Int64
	mu      sync.Mutex
	on      map[string]bool
}

func (n *simNemesis) Apply(_ context.Context, t Target, _ map[string]string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.on[t.Name] {
		return nil
	}
	n.on[t.Name] = true
	n.applied.Add(1)
	if n.outage {
		n.store.down.Add(1)
	}
	return nil
}

func (n *simNemesis) Heal(_ context.Context, t Target) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.on[t.Name] {
		return nil // idempotent
	}
	delete(n.on, t.Name)
	if n.outage {
		n.store.down.Add(-1)
	}
	return nil
}

// DryRun runs one simulated chaos run and checks its history.
func DryRun(ctx context.Context, cfg DryRunConfig) (*DryRunResult, error) {
	if cfg.VirtualMs <= 0 || cfg.Scale <= 0 || cfg.Groups < 1 {
		return nil, errors.New("dry run: length, scale and groups must be positive")
	}
	p := DefaultParams(cfg.Seed, bench.Tier0Rig, cfg.VirtualMs, cfg.Groups)
	sch, err := Generate(p)
	if err != nil {
		return nil, err
	}
	store := &simStore{m: map[string]int64{}, prev: map[string]int64{}, mutant: cfg.Mutant}
	nems := map[NemesisID]Nemesis{}
	var all []*simNemesis
	for _, e := range sch.Events {
		if nems[e.Nemesis] == nil {
			n := &simNemesis{store: store, outage: e.Nemesis != N8, on: map[string]bool{}}
			nems[e.Nemesis] = n
			all = append(all, n)
		}
	}
	env := &simEnv{start: time.Now(), scale: cfg.Scale, groups: cfg.Groups}
	real := time.Duration(float64(cfg.VirtualMs)/cfg.Scale) * time.Millisecond
	rec := NewRecorder()
	rcfg := RegisterConfig{Workload: WMono, Clients: 6, Writers: 2, Keys: 4, Rate: 200, Duration: real,
		OpTimeout: time.Second, Seed: cfg.Seed, Host: "sim", Group: 0}

	var wg sync.WaitGroup
	var runErr, drvErr error
	var rr *RunRecord
	wg.Add(2)
	go func() { defer wg.Done(); rr, runErr = Run(ctx, sch, nems, env, DefaultOptions()) }()
	go func() { defer wg.Done(); drvErr = RunRegister(ctx, rcfg, store.dial, rec) }()
	wg.Wait()
	if runErr != nil {
		return nil, runErr
	}
	if drvErr != nil {
		return nil, drvErr
	}
	h := rec.History(nil)
	res, err := Check(h, Config{Linearizable: true})
	if err != nil {
		return nil, err
	}
	out := &DryRunResult{Schedule: sch, Record: rr, History: h, Check: res, Ops: map[OpType]int{}}
	for _, o := range h.Ops {
		out.Ops[o.Type]++
	}
	for _, n := range all {
		if n.outage {
			out.Outages += int(n.applied.Load())
		}
	}
	return out, nil
}
