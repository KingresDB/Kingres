// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fakeRetryPorts is a PauseRetryPorts over a list of paused tasks.
type fakeRetryPorts struct {
	mu        sync.Mutex
	paused    []PausedTask
	notLead   bool
	resumeFn  func(t PausedTask) error
	resumed   []int64
	audits    []map[string]any
	giveUps   []string
	settled   []int64
	afterList func() // runs after Paused answered, before the loop acts (the window of the race)
}

func (f *fakeRetryPorts) Paused(context.Context) ([]PausedTask, error) {
	f.mu.Lock()
	if f.notLead {
		f.mu.Unlock()
		return nil, ErrAutoNotLeader
	}
	out := append([]PausedTask(nil), f.paused...)
	hook := f.afterList
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return out, nil
}

func (f *fakeRetryPorts) Resume(_ context.Context, t PausedTask) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resumeFn != nil {
		if err := f.resumeFn(t); err != nil {
			return err
		}
	}
	f.resumed = append(f.resumed, t.ID)
	return nil
}

func (f *fakeRetryPorts) Audit(_ context.Context, _ PausedTask, d map[string]any) {
	f.mu.Lock()
	f.audits = append(f.audits, d)
	f.mu.Unlock()
}

func (f *fakeRetryPorts) GiveUp(_ context.Context, t PausedTask, msg string) {
	f.mu.Lock()
	f.giveUps = append(f.giveUps, fmt.Sprintf("%d: %s", t.ID, msg))
	f.mu.Unlock()
}

func (f *fakeRetryPorts) Settled(_ context.Context, t PausedTask) {
	f.mu.Lock()
	f.settled = append(f.settled, t.ID)
	f.mu.Unlock()
}

func (f *fakeRetryPorts) Log(string, ...any) {}

func transientTask(id int64) PausedTask {
	return PausedTask{ID: id, Kind: KindFailover, Server: "s1", Detail: task.TransientPausePrefix + "could not connect to node 6"}
}

func newRetry(f *fakeRetryPorts, clock *time.Time) *PauseRetry {
	return &PauseRetry{P: f, First: 30 * time.Second, Max: 5 * time.Minute, Window: 30 * time.Minute, MaxTries: 12, Now: func() time.Time { return *clock }}
}

// The first repetition waits for the first delay, the next ones double up to the cap, and each one is audited.
func TestAPausedTaskIsRepeatedWithABoundedBackoff(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	f := &fakeRetryPorts{paused: []PausedTask{transientTask(7)}}
	r := newRetry(f, &now)
	var at []time.Duration
	start := now
	for i := 0; i < 400 && len(at) < 8; i++ {
		got, err := r.Step(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 1 {
			at = append(at, now.Sub(start))
		}
		now = now.Add(5 * time.Second)
	}
	want := []time.Duration{30 * time.Second, 90 * time.Second, 210 * time.Second, 450 * time.Second, 750 * time.Second, 1050 * time.Second, 1350 * time.Second, 1650 * time.Second}
	if fmt.Sprint(at) != fmt.Sprint(want) {
		t.Fatalf("repetitions at %v, want %v", at, want)
	}
	if len(f.audits) != 8 || f.audits[0]["retry"] != 1 || f.audits[7]["retry"] != 8 {
		t.Errorf("every repetition is audited with its number: %v", f.audits)
	}
}

// The repetitions end after the number of tries; the alert says so, the task stays paused and nothing more is resumed.
func TestTheRepetitionsEndAfterTheNumberOfTries(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	f := &fakeRetryPorts{paused: []PausedTask{transientTask(7)}}
	r := newRetry(f, &now)
	r.Window = 24 * time.Hour
	r.First, r.Max = time.Second, time.Second
	for i := 0; i < 100; i++ {
		if _, err := r.Step(context.Background()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(2 * time.Second)
	}
	if len(f.resumed) != 12 {
		t.Fatalf("%d repetitions, want 12", len(f.resumed))
	}
	if len(f.giveUps) != 1 {
		t.Fatalf("the end is told once: %v", f.giveUps)
	}
	if last := f.audits[len(f.audits)-1]; last["retry"] != "ended" {
		t.Errorf("the end is audited: %v", last)
	}
}

// The repetitions end when the time window is over, even before the number of tries.
func TestTheRepetitionsEndAfterTheWindow(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	f := &fakeRetryPorts{paused: []PausedTask{transientTask(7)}}
	r := newRetry(f, &now)
	r.Window = 10 * time.Minute
	for i := 0; i < 400; i++ {
		if _, err := r.Step(context.Background()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(5 * time.Second)
	}
	if len(f.resumed) != 4 || len(f.giveUps) != 1 {
		t.Fatalf("resumed %v give-ups %v (four repetitions at 30, 90, 210 and 450 s; the fifth would be at 930 s, past the window)", f.resumed, f.giveUps)
	}
}

// A server that is not the leader does nothing and forgets its counts; the next leader starts its own.
func TestOnlyTheLeaderRepeats(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	f := &fakeRetryPorts{paused: []PausedTask{transientTask(7)}, notLead: true}
	r := newRetry(f, &now)
	for i := 0; i < 50; i++ {
		if got, err := r.Step(context.Background()); err != nil || len(got) != 0 {
			t.Fatalf("%v %v", got, err)
		}
		now = now.Add(10 * time.Second)
	}
	if len(f.resumed) != 0 || r.tasks != nil {
		t.Fatalf("a server that is not the leader resumed %v and kept %v", f.resumed, r.tasks)
	}
}

// Two pauses of one task that follow each other (the step ran again and paused again) share one bound.
func TestRepeatedPausesOfOneTaskShareTheBound(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	f := &fakeRetryPorts{paused: []PausedTask{transientTask(7)}}
	r := newRetry(f, &now)
	r.First, r.Max, r.MaxTries = time.Second, time.Second, 3
	for i := 0; i < 40; i++ {
		// the task is running (not listed) every other look, as while a repeated step runs
		f.mu.Lock()
		if i%2 == 1 {
			f.paused = nil
		} else {
			f.paused = []PausedTask{transientTask(7)}
		}
		f.mu.Unlock()
		if _, err := r.Step(context.Background()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(2 * time.Second)
	}
	if len(f.resumed) != 3 || len(f.giveUps) != 1 {
		t.Fatalf("resumed %v give-ups %v", f.resumed, f.giveUps)
	}
}

// What is a transient cause: a node that did not become ready, a server that did not answer, an instance that is not up. What is not: every answer that needs a decision.
func TestTransientCause(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"node not ready for the whole wait", fail(CodePromoteIncomplete, true, "the node to promote did not become ready within 2m0s: could not connect to node 6 (kdb-0:6433)"), true},
		{"server unreachable", fmt.Errorf("hold the lease: %w", ErrUnreachable), true},
		{"instance starting up", startingUp(), true},
		{"network error", fmt.Errorf("x: %w", &net.OpError{Op: "dial", Err: errors.New("no such host")}), true},
		{"refused by a role", &pgconn.PgError{Code: "42501"}, false},
		{"another failover changed the term", fail(CodeSuperseded, false, "another failover changed the catalog term"), false},
		{"promotion not safe", fail(CodePromoteUnsafe, false, "x"), false},
		{"lease held elsewhere", fail(CodeLeaseHeldElsewhere, false, "x"), false},
		{"quorum", fail(CodeQuorumUnavailable, true, "x"), false},
		{"nil", nil, false},
	} {
		if got := transientCause(c.err); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
