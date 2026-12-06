// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 0.3.1: the watchdog of a primary ends with its instance, so the instance manager tells the lease manager when the primary was started. The
// watchdog is started at once, with the rest of the lease in its file, and only while this server holds a valid lease of an enforced group. The stub that
// starts the watchdog reads the file at the moment of the call: the file must already be new (a watchdog started beside a stale file would count a fresh
// validity from "seq changed").
func TestInstanceStartedStartsTheWatchdogOnlyUnderAHeldLeaseOfAnEnforcedGroup(t *testing.T) {
	ctx := context.Background()
	mark := func(r *rig, name string) {
		if err := os.MkdirAll(filepath.Join(r.dir, "lease"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(MarkerPath(filepath.Join(r.dir, "lease"), name, 1), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type tc struct {
		name  string
		setup func(r *rig)
		want  bool
	}
	cases := []tc{
		{"lease held, enforced", func(r *rig) {}, true},
		{"group not enforced", func(r *rig) { *r.enf = false }, false},
		{"lease run out", func(r *rig) { r.clk.Advance(dur) }, false},
		{"lease lost, clock still inside the validity", func(r *rig) {
			r.m.mu.Lock()
			r.m.groups[1].lost = true
			r.m.mu.Unlock()
		}, false},
		{"less than a millisecond of the lease left", func(r *rig) {
			r.m.mu.Lock()
			left := r.m.groups[1].validUntil - r.m.c.Margin - r.m.c.Clock.Mono()
			r.m.mu.Unlock()
			r.clk.Advance(left - 500*time.Microsecond)
		}, false},
		{"the file cannot be written", func(r *rig) {
			blocker := filepath.Join(r.dir, "blocker")
			if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.m.c.WatchdogFile = filepath.Join(blocker, "lease.json")
		}, false},
		{"fence marker on disk", func(r *rig) { mark(r, FencedMarker) }, false},
		{"lease given up", func(r *rig) { mark(r, RelinquishedMarker) }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, []string{"a"}, true)
			wf := filepath.Join(r.dir, "instance", "lease.json")
			if err := os.MkdirAll(filepath.Dir(wf), 0o700); err != nil {
				t.Fatal(err)
			}
			r.m.c.WatchdogFile = wf
			var seqAtStart uint64
			var validAtStart int64
			ensured := 0
			r.m.c.EnsureWatchdog = func() {
				ensured++
				if b, err := os.ReadFile(r.m.c.WatchdogFile); err == nil {
					_ = b
					f := readWD(t, r.m.c.WatchdogFile)
					seqAtStart, validAtStart = f.Seq, f.ValidMs
				}
			}
			r.m.Renew(ctx)
			before := ensured
			beforeSeq := readWD(t, wf).Seq
			r.clk.Advance(time.Second)
			c.setup(r)
			seqAtStart, validAtStart = 0, 0
			r.m.InstanceStarted(1)
			got := ensured - before
			if c.want {
				if got != 1 {
					t.Fatalf("the watchdog was started %d times, want once", got)
				}
				if seqAtStart == beforeSeq || seqAtStart == 0 || validAtStart <= 0 || validAtStart > (dur-margin).Milliseconds() {
					t.Fatalf("at the start of the watchdog its file was not the new one with the rest of the lease: seq %d (before %d), validMs %d", seqAtStart, beforeSeq, validAtStart)
				}
				return
			}
			if got != 0 {
				t.Fatalf("the watchdog was started %d times, want none", got)
			}
			if f := readWD(t, wf); f.Seq != beforeSeq && r.m.c.WatchdogFile == wf {
				t.Fatalf("a file was written without a lease held: %+v", f)
			}
		})
	}
}
