// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"path/filepath"
	"testing"
)

// A group that this server gave away, while the cached topology (the catalog) still names this server as its primary, has no lease state and no round: the
// sign-in gate must not wait for it, its instance being stopped. While an instance runs the gate stays.
func TestConfirmingIsNotTrueForAGroupHandedOverWhoseInstanceIsStopped(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, []string{"a", "b", "c"}, true)
	r.m.Renew(ctx)
	r.settle(t)
	r.inst.mu.Lock()
	r.inst.running = false
	r.inst.mu.Unlock()
	if _, err := r.m.Transfer(ctx, 1, "b"); err != nil {
		t.Fatal(err)
	}
	restarted := func() *Manager {
		m, err := New(Config{Self: "a", Clock: r.clk, Duration: dur, Renew: 1, Margin: margin, Dir: filepath.Join(r.dir, "lease"),
			Grantor: r.m.c.Grantor, Voter: r.voter, Source: fakeSource{r.m.topo}, Instance: r.inst, Enforced: func(int32) bool { return true }})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for name, m := range map[string]*Manager{"running": r.m, "restarted": restarted()} {
		if m.Confirming() {
			t.Errorf("%s: confirming for a group that was handed over and runs nowhere here", name)
		}
	}
	r.inst.mu.Lock()
	r.inst.running = true
	r.inst.mu.Unlock()
	for name, m := range map[string]*Manager{"running": r.m, "restarted": restarted()} {
		if !m.Confirming() {
			t.Errorf("%s: a primary that runs with no lease must still keep sign-ins out", name)
		}
	}
}
