// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"path/filepath"
	"testing"
	"time"
)

// A claim past its life goes on only when a majority has recorded it for this server and nobody else holds a lease (ADR 0091).
func TestAnExpiredClaim(t *testing.T) {
	for name, c := range map[string]struct {
		recorded []string // grantors that hold the raised epoch for s0
		down     string
		holder   string // a server that holds the lease when s0 comes back
		goesOn   bool
		kept     bool // the marker stays
	}{
		"recorded by a majority":                {recorded: []string{"s0", "s1"}, goesOn: true},
		"recorded by a minority":                {recorded: []string{"s0"}},
		"too few answer to tell":                {recorded: []string{"s0", "s1"}, down: "s1", kept: true},
		"recorded, and another server holds it": {recorded: []string{"s0", "s1", "s2"}, holder: "s1", kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, 1, 3, false, false)
			defer w.drain()
			s0 := w.servers["s0"]
			old := s0.dir.epoch
			if old == 0 {
				t.Fatal("the rule is not on")
			}
			w.crash(s0)
			made := w.now()
			w.clk.Advance(ClaimLife + time.Minute)
			if c.holder != "" {
				if err := w.servers[c.holder].m.Adopt(mg, AdoptHolder); err != nil {
					t.Fatal(err)
				}
				w.ticks(4)
			}
			for _, n := range c.recorded {
				if err := w.servers[n].g.Learn([]GroupRecord{{Group: mg, Epoch: old + 1, Owner: "s0"}}, w.members); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Join(s0.root, "lease")
			if err := writeClaim(dir, mg, Claim{At: old, raised: old + 1, Made: made}); err != nil {
				t.Fatal(err)
			}
			if c.down != "" {
				w.crash(w.servers[c.down])
			}
			w.boot(s0)
			w.ticks(12)
			_, kept := readClaim(dir, mg)
			if got := s0.dir.epoch == old+1; got != c.goesOn || kept != c.kept {
				t.Fatalf("epoch %d (from %d), marker kept %t, running %t: %s", s0.dir.epoch, old, kept, s0.dir.running, s0.m.HeldReason())
			}
			if c.goesOn && !s0.dir.running {
				t.Fatalf("not started: %s", s0.m.HeldReason())
			}
			if c.down != "" {
				w.boot(w.servers[c.down])
				w.ticks(12)
				if s0.dir.epoch != old+1 || !s0.dir.running {
					t.Fatalf("does not go on when the server is back: epoch %d, %s", s0.dir.epoch, s0.m.HeldReason())
				}
			}
		})
	}
}
