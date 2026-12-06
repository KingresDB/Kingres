// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"errors"
	"fmt"
	"sort"
)

// Target is what a selector resolved to at the moment of an event; the history
// records it.
type Target struct {
	Name string // instance, server or link, as the nemesis understands it
	Info string
}

// Nemesis injects one kind of fault. Heal is idempotent and is also called
// when the driver is interrupted. The real nemeses live outside this package
// and are the only code that touches a process, a rule or a device.
type Nemesis interface {
	Apply(ctx context.Context, t Target, args map[string]string) error
	Heal(ctx context.Context, t Target) error
}

// Env is the world the runner sees: the clock, the monitor and the topology.
// A fake is used in tests.
type Env interface {
	// NowMs is the elapsed time of the run in milliseconds.
	NowMs() int64
	// SleepUntil waits until NowMs() >= atMs or the context ends.
	SleepUntil(ctx context.Context, atMs int64) error
	Observe() Observation
	Resolve(sel Selector, group int) (Target, error)
	// Signals returns what the monitor saw for one group in the window
	// [sinceMs, untilMs]. A signal of another group, or after the next fault
	// was applied, is not the evidence of this event (design 12.3 rule 1).
	Signals(sinceMs, untilMs int64, group int) []Signal
	// WaitTrigger blocks until the trigger fires and returns the observed time.
	WaitTrigger(ctx context.Context, tr Trigger) (int64, error)
}

// Options are the limits of a run.
type Options struct {
	// StableTimeoutMs is how long the runner waits for a stable cluster before
	// an event (10 minutes in the design).
	StableTimeoutMs int64
	// PollMs is the monitor interval (at most 500).
	PollMs int64
}

// DefaultOptions are the values of design 12.5.
func DefaultOptions() Options { return Options{StableTimeoutMs: 10 * 60 * 1000, PollMs: 500} }

// Entry kinds of the record.
const (
	EntryApply    = "apply"
	EntryHeal     = "heal"
	EntrySkip     = "skip"
	EntryNoStable = "no_stable_cluster"
	EntryError    = "error"
)

// Entry is one line of the record of the run.
type Entry struct {
	AtMs      int64
	Kind      string
	Event     int
	Nemesis   NemesisID
	Target    Target
	Mechanism Mechanism
	Detail    string
}

// RunRecord is the outcome of a run of the scheduler.
type RunRecord struct {
	Entries []Entry
	Budget  BudgetState
	// AutoFailovers counts events labelled A: only these count toward the
	// exit criterion for automatic failover (design 12.3 rule 2).
	AutoFailovers int
	// Healed counts faults healed, Applied counts faults applied.
	Applied, Healed int
	Interrupted     bool
}

type pending struct {
	ev      Event
	target  Target
	nem     Nemesis
	healAt  int64
	applyAt int64
}

// Run applies the schedule through the nemeses. Every fault that was applied
// is healed before Run returns, also when the context is cancelled or a nemesis
// fails (the heal runs on a context that survives the cancellation).
func Run(ctx context.Context, s *Schedule, nems map[NemesisID]Nemesis, env Env, opt Options) (*RunRecord, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	for _, e := range s.Events {
		if nems[e.Nemesis] == nil {
			return nil, fmt.Errorf("no nemesis registered for %s (event %d)", e.Nemesis, e.ID)
		}
	}
	if opt.StableTimeoutMs <= 0 || opt.PollMs <= 0 || opt.PollMs > 500 {
		return nil, errors.New("options: the stable timeout is positive and the poll interval is at most 500 ms")
	}
	rec := &RunRecord{}
	var live []pending
	var applied []int64 // the apply time of every event so far
	healCtx := context.WithoutCancel(ctx)

	healOne := func(p pending) {
		err := p.nem.Heal(healCtx, p.target)
		now := env.NowMs()
		if err != nil {
			rec.Entries = append(rec.Entries, Entry{AtMs: now, Kind: EntryError, Event: p.ev.ID, Nemesis: p.ev.Nemesis, Target: p.target, Detail: "heal: " + err.Error()})
			return
		}
		until := now
		for _, a := range applied {
			if a > p.applyAt && a < until {
				until = a
			}
		}
		mech := LabelMechanism(env.Signals(p.applyAt, until, p.ev.Group))
		if mech == MechAuto {
			rec.AutoFailovers++
		}
		rec.Healed++
		rec.Entries = append(rec.Entries, Entry{AtMs: now, Kind: EntryHeal, Event: p.ev.ID, Nemesis: p.ev.Nemesis, Target: p.target, Mechanism: mech})
	}
	healDue := func(upTo int64) {
		sort.SliceStable(live, func(i, j int) bool { return live[i].healAt < live[j].healAt })
		for len(live) > 0 && live[0].healAt <= upTo {
			p := live[0]
			live = live[1:]
			healOne(p)
		}
	}
	healAll := func() {
		sort.SliceStable(live, func(i, j int) bool { return live[i].healAt < live[j].healAt })
		for _, p := range live {
			healOne(p)
		}
		live = nil
	}
	defer healAll()

	// waitUntil sleeps to atMs, healing what falls due on the way.
	waitUntil := func(atMs int64) error {
		for {
			sort.SliceStable(live, func(i, j int) bool { return live[i].healAt < live[j].healAt })
			next := atMs
			if len(live) > 0 && live[0].healAt < next {
				next = live[0].healAt
			}
			if err := env.SleepUntil(ctx, next); err != nil {
				return err
			}
			healDue(env.NowMs())
			if env.NowMs() >= atMs {
				return nil
			}
		}
	}

	for _, ev := range s.Events {
		at := ev.AtMs
		if ev.Trigger != nil {
			t, err := env.WaitTrigger(ctx, *ev.Trigger)
			if err != nil {
				rec.Interrupted = true
				return rec, err
			}
			at = t
		}
		if err := waitUntil(at); err != nil {
			rec.Interrupted = true
			return rec, err
		}
		// Pacing: wait for a stable cluster, with a timeout.
		deadline := env.NowMs() + opt.StableTimeoutMs
		for !env.Observe().Stable {
			if env.NowMs() >= deadline {
				rec.Budget.MarkNoStable(ev, env.NowMs())
				rec.Entries = append(rec.Entries, Entry{AtMs: env.NowMs(), Kind: EntryNoStable, Event: ev.ID, Nemesis: ev.Nemesis})
				break
			}
			if err := waitUntil(env.NowMs() + opt.PollMs); err != nil {
				rec.Interrupted = true
				return rec, err
			}
		}
		tgt, err := env.Resolve(ev.Selector, ev.Group)
		if err != nil {
			// The topology no longer has such a target: the event is
			// skipped and the record says so.
			rec.Entries = append(rec.Entries, Entry{AtMs: env.NowMs(), Kind: EntrySkip, Event: ev.ID, Nemesis: ev.Nemesis, Detail: err.Error()})
			continue
		}
		rec.Budget.Apply(ev, env.Observe())
		n := nems[ev.Nemesis]
		applyAt := env.NowMs()
		if err := n.Apply(ctx, tgt, ev.Args); err != nil {
			// A partial apply is healed at once.
			rec.Entries = append(rec.Entries, Entry{AtMs: applyAt, Kind: EntryError, Event: ev.ID, Nemesis: ev.Nemesis, Target: tgt, Detail: "apply: " + err.Error()})
			_ = n.Heal(healCtx, tgt)
			continue
		}
		rec.Applied++
		rec.Entries = append(rec.Entries, Entry{AtMs: applyAt, Kind: EntryApply, Event: ev.ID, Nemesis: ev.Nemesis, Target: tgt})
		applied = append(applied, applyAt)
		live = append(live, pending{ev: ev, target: tgt, nem: n, applyAt: applyAt, healAt: applyAt + ev.HealAfterMs})
	}
	// After the last event, run to the end of the schedule, healing on time.
	if err := waitUntil(s.DurationMs); err != nil {
		rec.Interrupted = true
		return rec, err
	}
	return rec, nil
}
