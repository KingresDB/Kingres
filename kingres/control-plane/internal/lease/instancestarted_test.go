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
// watchdog is started at once, with the rest of the lease in its file, and only while this server holds a valid lease of an enforced group.
func TestInstanceStartedStartsTheWatchdogOnlyUnderAHeldLeaseOfAnEnforcedGroup(t *testing.T) {
	ctx := context.Background()
	type tc struct {
		name  string
		setup func(r *rig)
		want  bool
	}
	cases := []tc{
		{"lease held, enforced", func(r *rig) {}, true},
		{"group not enforced", func(r *rig) { *r.enf = false }, false},
		{"lease run out", func(r *rig) { r.clk.Advance(dur) }, false},
		{"fence marker on disk", func(r *rig) {
			if err := os.MkdirAll(filepath.Join(r.dir, "lease"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(MarkerPath(filepath.Join(r.dir, "lease"), FencedMarker, 1), []byte("fenced\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"lease given up", func(r *rig) {
			if err := os.MkdirAll(filepath.Join(r.dir, "lease"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(MarkerPath(filepath.Join(r.dir, "lease"), RelinquishedMarker, 1), []byte("x\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, []string{"a"}, true)
			wf := filepath.Join(r.dir, "instance", "lease.json")
			if err := os.MkdirAll(filepath.Dir(wf), 0o700); err != nil {
				t.Fatal(err)
			}
			ensured := 0
			r.m.c.WatchdogFile = wf
			r.m.c.EnsureWatchdog = func() { ensured++ }
			r.m.Renew(ctx)
			before := ensured
			beforeSeq := readWD(t, wf).Seq
			r.clk.Advance(time.Second)
			c.setup(r)
			r.m.InstanceStarted(1)
			got := ensured - before
			if c.want && got != 1 {
				t.Fatalf("the watchdog was started %d times, want once", got)
			}
			if !c.want && got != 0 {
				t.Fatalf("the watchdog was started %d times, want none", got)
			}
			if f := readWD(t, wf); c.want && (f.Seq == beforeSeq || f.ValidMs <= 0 || f.ValidMs > (dur-margin).Milliseconds()) {
				t.Fatalf("the file of the new watchdog must carry the rest of the lease, never more: %+v (before seq %d)", f, beforeSeq)
			} else if !c.want && f.Seq != beforeSeq {
				t.Fatalf("a file was written without a lease held: %+v", f)
			}
		})
	}
}
