// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"testing"
)

// The claim of a retake is void when the owner of the newer epoch renews after it was made (issue 120: the lease of a bootstrap that was given up was still being
// renewed). Once it is let go of, asking again takes the group back.
func TestARetakeThatWasVoidedSucceedsTheNextTime(t *testing.T) {
	ctx := context.Background()
	w, s0, s1, e := overtaken(t)
	if err := s1.m.Adopt(mg, AdoptHolder); err != nil {
		t.Fatal(err)
	}
	w.ticks(10)
	if err := s0.m.Retake(ctx, mg, []string{"s1"}, nil); err != nil {
		t.Fatal(err)
	}
	w.ticks(30)
	if _, ok := readClaim(s0.m.c.Dir, mg); ok || s0.dir.epoch >= e || s0.m.Holds(mg) {
		t.Fatalf("the claim is not void: claim %v epoch %d holds %v", ok, s0.dir.epoch, s0.m.Holds(mg))
	}
	s1.m.Unadopt(mg)
	w.ticks(20)
	if err := s0.m.Retake(ctx, mg, []string{"s1"}, nil); err != nil {
		t.Fatal(err)
	}
	w.ticks(30)
	if s0.dir.epoch <= e || !s0.m.Holds(mg) {
		t.Fatalf("not taken back: epoch %d holds %v why %q", s0.dir.epoch, s0.m.Holds(mg), s0.m.HeldReason())
	}
	w.drain()
}
