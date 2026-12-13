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
// stop of the service), so a refused start is not an error: it is tried again after a pause that doubles up to a minute.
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
	// Start starts the instance; it is the start of the instance manager and passes its gates.
	Start func(ctx context.Context, id int) error
	// Allowed says whether the supervisor may start the instance of the group now: a group whose lease this server must hold is started only while it
	// holds it (nil: always).
	Allowed func(group int32) bool
	// Refused says that an error of Start is a gate that holds the instance back on purpose (a fence marker, a restore, the stop of the service, a move of
	// the WAL) and not a failure to start (nil: none is).
	Refused func(err error) bool
	// Note tells the outcome of a restart for the alerts and the log of the server (nil: nothing). started is false for a start that failed.
	Note func(p Primary, crashedFor time.Duration, started bool, err error)
}

// Supervisor looks at the primary instances of one server.
type Supervisor struct {
	P   Ports
	Log *slog.Logger
	// Interval is the pause between two looks (default 2 s); MaxPause bounds the pause after a failed start (default 1 minute).
	Interval, MaxPause time.Duration
	Now                func() time.Time

	mu    sync.Mutex
	state map[int]*crash
}

// crash is what is known of an instance that was seen crashed.
type crash struct {
	since time.Time
	// next is the earliest time of the next start; pause the pause that follows a failure of the start under way.
	next  time.Time
	pause time.Duration
	tries int
	// heldLogged says that the log has told about a gate that holds the instance back.
	heldLogged bool
}

const (
	defaultInterval = 2 * time.Second
	firstPause      = 5 * time.Second
	defaultMaxPause = time.Minute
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

// Step is one look at every primary: the instances found crashed are started, those that run again are forgotten. It returns the ids it started.
func (s *Supervisor) Step(ctx context.Context) []int {
	s.mu.Lock()
	if s.state == nil {
		s.state = map[int]*crash{}
	}
	s.mu.Unlock()
	prim := s.P.Primaries()
	sort.Slice(prim, func(i, j int) bool { return prim[i].ID < prim[j].ID })
	live := map[int]bool{}
	var started []int
	for _, p := range prim {
		live[p.ID] = true
		if ctx.Err() != nil {
			break
		}
		if s.look(ctx, p) {
			started = append(started, p.ID)
		}
	}
	// An instance that is not a primary any more (a failover, a rebuild) is not judged by what it was.
	s.mu.Lock()
	for id := range s.state {
		if !live[id] {
			delete(s.state, id)
		}
	}
	s.mu.Unlock()
	return started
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
	} else {
		// A crash that was seen stays until the instance runs: the first look at it may have removed the proof (a zombie postmaster is cleared by the
		// stale lock check of anyone who asks whether the instance runs), and a start that failed is repeated.
		if up, err := s.P.Running(ctx, p.ID); err == nil && up {
			s.mu.Lock()
			delete(s.state, p.ID)
			s.mu.Unlock()
			return false
		}
	}
	if s.now().Before(c.next) {
		return false
	}
	if s.P.Allowed != nil && !s.P.Allowed(p.Group) {
		return false // the lease of the group is not held now: the lease manager decides what runs
	}
	c.tries++
	err := s.P.Start(ctx, p.ID)
	if err == nil {
		s.mu.Lock()
		delete(s.state, p.ID)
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
		if !c.heldLogged {
			c.heldLogged = true
			s.log().Info("a crashed primary instance is held back from its start", "instance", p.ID, "group", p.Group, "error", err)
		}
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

// Run looks every Interval until ctx ends.
func (s *Supervisor) Run(ctx context.Context) {
	for ctx.Err() == nil {
		s.Step(ctx)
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
