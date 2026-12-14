// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package supervise starts a primary instance again after its postmaster ended without a shutdown (a SIGKILL, the out-of-memory killer, a lost process).
//
// Before this package nothing did: the lease manager starts a primary only after it fenced it or found it stopped at the start of kingresd, the standby agent
// starts standbys, and the automatic failover looks at servers whose heartbeats stopped. A primary whose postmaster was killed while its kingresd went on
// renewing the lease stayed down, its shard group refused every write, and no failover started because the server was alive (found by the benchmark of
// phase 17, finding F-1).
//
// The supervisor only restarts what crashed. It never starts an instance that was stopped (the lock file of an orderly end is gone, see
// instance.Manager.Crashed), and the start it makes goes through the same gates as every other start (the lease markers, a restore, a move of the WAL, the
// stop of the service), so a refused start is not an error: it is tried again after a pause that doubles up to a minute. A primary that starts and dies
// again (a crash loop) is started with the same growing pause, so that it is not restarted, with a crash recovery each time, at every look.
package supervise

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"
)

// Primary is a primary instance of this server.
type Primary struct {
	// ID is the directory id of the instance and Group the shard group it serves (negative: not known).
	ID    int
	Group int32
}

// Ports is what the supervisor reads and does.
type Ports struct {
	// Primaries lists the primary instances of this server whose data directory is complete.
	Primaries func() []Primary
	// Crashed says that the postmaster of the instance ended without a shutdown (instance.Manager.Crashed).
	Crashed func(ctx context.Context, id int) (bool, error)
	// Running says that the instance runs (instance.Manager.Running).
	Running func(ctx context.Context, id int) (bool, error)
	// Start starts the instance; it is the start of the instance manager and passes its gates. A server with a lease manager makes it through the lease
	// manager, which orders it against a fence (lease.Manager.StartIfHeld).
	Start func(ctx context.Context, p Primary) error
	// Allowed says whether the supervisor may start the instance of the group now: a group whose lease this server must hold is started only while it
	// holds it (nil: always).
	Allowed func(group int32) bool
	// Refused says that an error of Start is a gate that holds the instance back on purpose (a fence marker, a restore, the stop of the service, a move of
	// the WAL) and not a failure to start (nil: none is).
	Refused func(err error) bool
	// Note tells the outcome of a restart for the alerts and the log of the server (nil: nothing). started is false for a start that failed.
	Note func(p Primary, crashedFor time.Duration, started bool, err error)
	// Loop is called when an instance crashed again soon after a restart of the supervisor (a crash loop): restarts counts the crashes of the loop and pause is
	// the wait before the next start (nil: nothing).
	Loop func(p Primary, restarts int, pause time.Duration)
}

// Supervisor looks at the primary instances of one server.
type Supervisor struct {
	P   Ports
	Log *slog.Logger
	// Interval is the pause between two looks (default 2 s); MaxPause bounds the pause after a failed start and between the restarts of a crash loop
	// (default 1 minute). An instance that runs for StableAfter (default 5 minutes) after a restart is not in a loop any more.
	Interval, MaxPause, StableAfter time.Duration
	Now                             func() time.Time

	mu    sync.Mutex
	state map[int]*crash
	hist  map[int]*history
	busy  map[int]bool
}

// crash is what is known of an instance that was seen crashed.
type crash struct {
	since time.Time
	// next is the earliest time of the next start; pause the pause that follows a failure of the start under way.
	next  time.Time
	pause time.Duration
	tries int
	// held is the reason of the gate that holds the instance back, as the log has told it ("" when it has not).
	held string
}

// history is what is known of the restarts of an instance that the supervisor made: it outlives the crash, so that a primary that starts and dies again is
// started with a growing pause (a crash loop) and not at every look.
type history struct {
	group     int32
	lastStart time.Time
	loops     int
	pause     time.Duration
}

// DefaultMaxPause is the longest wait between two starts of a primary that crashes in a loop (the pauses are 5, 10, 20, 40 and then this long). The alert
// about shard groups without a primary holds longer than this, so that a loop on another server does not open and close it.
const DefaultMaxPause = time.Minute

const (
	defaultInterval    = 2 * time.Second
	firstPause         = 5 * time.Second
	defaultMaxPause    = DefaultMaxPause
	defaultStableAfter = 5 * time.Minute
)

func (s *Supervisor) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Supervisor) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.DiscardHandler)
}

// Step is one look at every primary: the instances found crashed are started, those that run again are forgotten. The primaries are looked at side by side
// (a slow start of one does not hold back another), and Step returns when all looks are over, with the ids it started.
func (s *Supervisor) Step(ctx context.Context) []int {
	var wg sync.WaitGroup
	var rm sync.Mutex
	var started []int
	s.dispatch(ctx, &wg, func(id int) { rm.Lock(); started = append(started, id); rm.Unlock() })
	wg.Wait()
	sort.Ints(started)
	return started
}

// dispatch begins one look for every primary that has none under way.
func (s *Supervisor) dispatch(ctx context.Context, wg *sync.WaitGroup, onStart func(id int)) {
	prim := s.P.Primaries()
	sort.Slice(prim, func(i, j int) bool { return prim[i].ID < prim[j].ID })
	live := map[int]bool{}
	for _, p := range prim {
		live[p.ID] = true
	}
	s.mu.Lock()
	if s.state == nil {
		s.state, s.hist, s.busy = map[int]*crash{}, map[int]*history{}, map[int]bool{}
	}
	// An instance that is not a primary any more (a failover, a rebuild) is not judged by what it was.
	for id := range s.state {
		if !live[id] {
			delete(s.state, id)
		}
	}
	for id := range s.hist {
		if !live[id] {
			delete(s.hist, id)
		}
	}
	s.mu.Unlock()
	for _, p := range prim {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		if s.busy[p.ID] {
			s.mu.Unlock()
			continue
		}
		s.busy[p.ID] = true
		s.mu.Unlock()
		wg.Add(1)
		go func(p Primary) {
			defer wg.Done()
			defer func() { s.mu.Lock(); delete(s.busy, p.ID); s.mu.Unlock() }()
			if s.look(ctx, p) && onStart != nil {
				onStart(p.ID)
			}
		}(p)
	}
}

// look judges one instance and starts it when it crashed; it reports whether a start succeeded.
func (s *Supervisor) look(ctx context.Context, p Primary) bool {
	s.mu.Lock()
	c := s.state[p.ID]
	s.mu.Unlock()
	if c == nil {
		crashed, err := s.P.Crashed(ctx, p.ID)
		if err != nil || !crashed {
			return false
		}
		c = &crash{since: s.now()}
		s.mu.Lock()
		s.state[p.ID] = c
		s.mu.Unlock()
		s.log().Warn("the postmaster of a primary instance ended without a shutdown; it is started again", "instance", p.ID, "group", p.Group)
		s.judgeLoop(p, c)
	}
	// A crash that was seen stays until the instance runs: the first look at it may have removed the proof, and a start that failed is repeated. An instance
	// that another path has started since (the lease manager, an operator) is not started again and is not reported as a restart of the supervisor.
	if s.P.Running != nil {
		if up, err := s.P.Running(ctx, p.ID); err == nil && up {
			s.mu.Lock()
			delete(s.state, p.ID)
			s.mu.Unlock()
			s.log().Info("a primary instance that crashed was started by another path", "instance", p.ID, "group", p.Group)
			return false
		}
	}
	if s.now().Before(c.next) {
		return false
	}
	if s.P.Allowed != nil && !s.P.Allowed(p.Group) {
		s.held(c, p, "the lease of the group is not held by this server, or the group is not known; the lease manager decides what runs", nil)
		return false
	}
	c.tries++
	err := s.P.Start(ctx, p)
	if err == nil {
		s.mu.Lock()
		delete(s.state, p.ID)
		h := s.hist[p.ID]
		if h == nil {
			h = &history{}
			s.hist[p.ID] = h
		}
		h.group, h.lastStart = p.Group, s.now()
		s.mu.Unlock()
		s.log().Warn("a primary instance that crashed runs again", "instance", p.ID, "group", p.Group, "after", s.now().Sub(c.since).Round(time.Millisecond), "attempts", c.tries)
		if s.P.Note != nil {
			s.P.Note(p, s.now().Sub(c.since), true, nil)
		}
		return true
	}
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return false
	}
	if s.P.Refused != nil && s.P.Refused(err) {
		// A gate holds the instance back on purpose: it is asked again at the next look, with no growing pause, so that the start follows the opening of the gate.
		c.tries--
		s.held(c, p, err.Error(), err)
		return false
	}
	if c.pause == 0 {
		c.pause = firstPause
	} else {
		c.pause *= 2
	}
	if limit := orDur(s.MaxPause, defaultMaxPause); c.pause > limit {
		c.pause = limit
	}
	c.next = s.now().Add(c.pause)
	s.log().Error("starting a primary instance that crashed", "instance", p.ID, "group", p.Group, "attempts", c.tries, "retry_in", c.pause, "error", err)
	if s.P.Note != nil {
		s.P.Note(p, s.now().Sub(c.since), false, err)
	}
	return false
}

// held logs a gate that holds a crashed instance back, once for each reason (a later, different reason is told as well).
func (s *Supervisor) held(c *crash, p Primary, why string, err error) {
	if c.held == why {
		return
	}
	c.held = why
	if err != nil {
		s.log().Info("a crashed primary instance is held back from its start", "instance", p.ID, "group", p.Group, "error", err)
		return
	}
	s.log().Info("a crashed primary instance is held back from its start", "instance", p.ID, "group", p.Group, "reason", why)
}

// judgeLoop is called when an instance was found crashed: when the supervisor started it less than StableAfter ago it is in a crash loop, and the start waits
// for a pause that doubles with every crash of the loop (up to MaxPause), so that a primary that starts and dies again is not restarted at every look, each
// time with a crash recovery.
func (s *Supervisor) judgeLoop(p Primary, c *crash) {
	s.mu.Lock()
	h := s.hist[p.ID]
	if h == nil || s.now().Sub(h.lastStart) >= orDur(s.StableAfter, defaultStableAfter) {
		delete(s.hist, p.ID) // it ran long enough: a new, single crash
		s.mu.Unlock()
		return
	}
	h.loops++
	if h.pause == 0 {
		h.pause = firstPause
	} else {
		h.pause *= 2
	}
	if limit := orDur(s.MaxPause, defaultMaxPause); h.pause > limit {
		h.pause = limit
	}
	c.next = s.now().Add(h.pause)
	loops, pause := h.loops, h.pause
	s.mu.Unlock()
	s.log().Error("a primary instance crashes again soon after it was started: a crash loop; the next start waits", "instance", p.ID, "group", p.Group, "crashes", loops+1, "retry_in", pause)
	if s.P.Loop != nil {
		s.P.Loop(p, loops, pause)
	}
}

// Looping lists the primaries that crashed again within StableAfter of a restart and have not run that long since (a crash loop), for the alerts of the server.
func (s *Supervisor) Looping() []Primary {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Primary
	for id, h := range s.hist {
		if h.loops > 0 && s.now().Sub(h.lastStart) < orDur(s.StableAfter, defaultStableAfter) {
			out = append(out, Primary{ID: id, Group: h.group})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Down lists the instances that were seen crashed and are not running again, with the time since the first look, for the alerts of the server.
func (s *Supervisor) Down() map[int]time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[int]time.Duration{}
	for id, c := range s.state {
		out[id] = s.now().Sub(c.since)
	}
	return out
}

// Run looks every Interval until ctx ends. A look that is still under way (a start that takes minutes) does not hold back the others and is not begun twice.
func (s *Supervisor) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	for ctx.Err() == nil {
		s.dispatch(ctx, &wg, nil)
		select {
		case <-ctx.Done():
		case <-time.After(orDur(s.Interval, defaultInterval)):
		}
	}
}

func orDur(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}
