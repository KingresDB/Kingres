// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"time"
)

// Nemesis is one kind of fault. Start injects it, Stop heals it. Stop must be safe to call when Start failed or was
// never called, and must be idempotent: the schedule always calls it before it returns.
type Nemesis interface {
	Name() string
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}

// Schedule runs nemeses beside a workload: after Delay it picks one of Nemeses at random, injects it, keeps it for
// For, heals it, waits Every, and repeats until ctx ends; the fault in force when ctx ends is healed first. Every
// start, stop and error is a Nemesis event of the history (process -1), which the checker counts and a reader of the
// history uses to see what happened when.
type Schedule struct {
	Nemeses []Nemesis
	Delay   time.Duration
	For     time.Duration
	Every   time.Duration
	Seed    int64
	// Sequential runs each nemesis once, in order, instead of drawing at random (the number of cycles is len(Nemeses)).
	Sequential bool
}

func note(rec *Recorder, name, what string) {
	rec.Add(Event{Process: -1, Type: NemesisEvent, F: name, Note: what})
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// Run blocks until ctx ends (or, for Sequential, until every nemesis ran once).
func (s Schedule) Run(ctx context.Context, rec *Recorder) {
	if len(s.Nemeses) == 0 {
		return
	}
	rng := rand.New(rand.NewSource(s.Seed)) //nolint:gosec // schedule randomness
	if !sleepCtx(ctx, s.Delay) {
		return
	}
	for i := 0; ; i++ {
		var n Nemesis
		if s.Sequential {
			if i >= len(s.Nemeses) {
				return
			}
			n = s.Nemeses[i]
		} else {
			n = s.Nemeses[rng.Intn(len(s.Nemeses))]
		}
		s.one(ctx, rec, n)
		if ctx.Err() != nil || !sleepCtx(ctx, s.Every) {
			return
		}
	}
}

func (s Schedule) one(ctx context.Context, rec *Recorder, n Nemesis) {
	note(rec, n.Name(), "start")
	if err := n.Start(ctx); err != nil {
		note(rec, n.Name(), "start failed: "+err.Error())
	}
	sleepCtx(ctx, s.For)
	// heal with a context that outlives the run
	hctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := n.Stop(hctx); err != nil {
		note(rec, n.Name(), "stop failed: "+err.Error())
		return
	}
	note(rec, n.Name(), "stop")
}

// Combined is a nemesis made of several that start together and stop in reverse order.
type Combined struct {
	Label string
	Parts []Nemesis
}

func (c Combined) Name() string { return c.Label }

func (c Combined) Start(ctx context.Context) error {
	var first error
	for _, p := range c.Parts {
		if err := p.Start(ctx); err != nil && first == nil {
			first = fmt.Errorf("%s: %w", p.Name(), err)
		}
	}
	return first
}

func (c Combined) Stop(ctx context.Context) error {
	var first error
	for i := len(c.Parts) - 1; i >= 0; i-- {
		if err := c.Parts[i].Stop(ctx); err != nil && first == nil {
			first = fmt.Errorf("%s: %w", c.Parts[i].Name(), err)
		}
	}
	return first
}

// funcNemesis builds a nemesis from two functions; the stop function runs once per start only.
type funcNemesis struct {
	name        string
	start, stop func(ctx context.Context) error
	mu          sync.Mutex
	active      bool
}

func (f *funcNemesis) Name() string { return f.name }

func (f *funcNemesis) Start(ctx context.Context) error {
	f.mu.Lock()
	f.active = true
	f.mu.Unlock()
	return f.start(ctx)
}

func (f *funcNemesis) Stop(ctx context.Context) error {
	f.mu.Lock()
	was := f.active
	f.active = false
	f.mu.Unlock()
	if !was {
		return nil
	}
	return f.stop(ctx)
}
