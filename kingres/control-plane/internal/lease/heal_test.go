// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A server that lost its grants file counts again once it has the records of enough of the others, and not before.
func TestBlankGrantorHeals(t *testing.T) {
	w := newWorld(t, 1, 3, false, false)
	w.ticks(10)
	s2 := w.servers["s2"]
	w.crash(s2)
	if err := os.Remove(filepath.Join(s2.root, "lease", GrantsFile)); err != nil {
		t.Fatal(err)
	}
	w.boot(s2)
	s1 := w.servers["s1"]
	w.crash(s1)
	s2.m.Heal(context.Background())
	if !s2.g.Blank() {
		t.Fatal("healed from one of the two others: a decision of the other two could be missing")
	}
	w.boot(s1)
	w.ticks(20)
	s2.m.Heal(context.Background())
	if s2.g.Blank() {
		t.Fatal("still blank with both others answering")
	}
	w.crash(s1)
	if _, err := w.servers["s0"].m.Records(context.Background(), w.members); err != nil {
		t.Fatal(err)
	}
	w.drain()
}
