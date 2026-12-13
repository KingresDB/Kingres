// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// H1: a start that something else than the lease manager makes (the supervisor of crashed primaries) is refused without the lease, runs while it is held,
// and does not leave an instance up when a fence arrived while it started: the fence found nothing running (the instance was not up yet) and only wrote its
// marker, so the start itself must look again and stop what it started.
func TestAStartByAnotherPathDoesNotSurviveAFenceThatArrivedDuringIt(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, []string{"a"}, true)
	inst := &fakeInstance{running: false}
	r.m.c.Instance = inst

	// No lease yet: refused, the start is not made.
	called := false
	err := r.m.StartIfHeld(ctx, 1, func(context.Context) error { called = true; return inst.Start(ctx) })
	if !errors.Is(err, instance.ErrLeaseRequired) || called {
		t.Fatalf("a start without the lease: err=%v called=%v", err, called)
	}

	r.m.Renew(ctx)
	r.m.wg.Wait()
	if !r.m.Holds(1) {
		t.Fatal("the lease is not held")
	}
	inst.mu.Lock()
	inst.running = false
	inst.mu.Unlock()

	// The lease is held: the start is made.
	if err := r.m.StartIfHeld(ctx, 1, inst.Start); err != nil {
		t.Fatalf("a start under a held lease: %v", err)
	}
	if up, _, _ := inst.state(); !up {
		t.Fatal("the instance was not started")
	}

	// A fence arrives while the instance starts.
	inst.mu.Lock()
	inst.running = false
	inst.mu.Unlock()
	err = r.m.StartIfHeld(ctx, 1, func(c context.Context) error {
		if ferr := r.m.Fence(c, 1); ferr != nil { // nothing runs yet: it writes its marker and stops nothing
			t.Errorf("Fence: %v", ferr)
		}
		return inst.Start(c)
	})
	if !errors.Is(err, instance.ErrLeaseRequired) {
		t.Fatalf("a start that a fence overtook was reported as %v", err)
	}
	if up, _, _ := inst.state(); up {
		t.Fatal("an instance without a lease stays up after a fence that came during its start")
	}
	// And the marker keeps the next start of this kind out.
	called = false
	if err := r.m.StartIfHeld(ctx, 1, func(context.Context) error { called = true; return nil }); !errors.Is(err, instance.ErrLeaseRequired) || called {
		t.Fatalf("a start with the fence marker in place: err=%v called=%v", err, called)
	}
}
