// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// The lock of the lease manager is taken by every round, by Check and by Holds. A call that waits on something outside the manager (the standby registry, a
// disk that stalls) must never run under it: a renewal round that waits for the lock past the lease is a lease that every grantor still honours judged lost
// and a healthy primary stopped with an immediate shutdown (kc3, 1405/09/24: the leases of three groups lapsed together, "last round took 1ms, started 25s ago").
// Info and Confirming asked Config.Enforced (and read files) with the lock held.
func TestInfoAndConfirmingDoNotHoldTheLockWhileTheyWaitOnOutsideState(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, []string{"a"}, true)
	r.m.Renew(ctx)
	if !r.m.Holds(1) {
		t.Fatal("the lease was not obtained")
	}
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	var asked atomic.Int32
	r.m.c.Enforced = func(int32) bool {
		if asked.Add(1) > 2 { // only the calls of Info and of Confirming wait
			return true
		}
		entered <- struct{}{}
		<-release
		return true
	}
	infoDone, confDone := make(chan struct{}), make(chan struct{})
	go func() { r.m.Info(); close(infoDone) }()
	<-entered
	r.clk.Advance(time.Second) // Confirming judges a group whose lease it cannot see as held only after the state was copied
	r.m.mu.Lock()
	r.m.groups[1].have = false // a group with no lease makes Confirming ask Enforced too
	r.m.mu.Unlock()
	go func() { r.m.Confirming(); close(confDone) }()
	<-entered
	ok := make(chan struct{})
	go func() {
		r.m.Check(ctx)
		r.m.Holds(1)
		close(ok)
	}()
	select {
	case <-ok:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("Check and Holds wait for Info or Confirming: the lock is held while Enforced is asked")
	}
	close(release)
	<-infoDone
	<-confDone
}
