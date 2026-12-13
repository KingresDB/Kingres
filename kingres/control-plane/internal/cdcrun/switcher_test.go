// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

func TestSwitcherFlipsOnlyWhenTheCommittedPositionPassesTheChunk(t *testing.T) {
	var marked []string
	s := &Switcher{Mark: func(_ context.Context, n string, _ cce.Position) error { marked = append(marked, n); return nil }}
	a, b := &applier.Table{Lenient: true}, &applier.Table{Lenient: true}
	s.Register("public.a", a)
	s.Register("public.b", b)
	s.SnapshotComplete("public.a", cce.PostgresPosition(100))
	s.SnapshotComplete("public.b", cce.PostgresPosition(300))
	got, err := s.Committed(context.Background(), cce.PostgresPosition(99))
	if err != nil || len(got) != 0 || !a.Lenient {
		t.Fatalf("%v %v", got, err)
	}
	got, _ = s.Committed(context.Background(), cce.PostgresPosition(100))
	if len(got) != 1 || a.Lenient || !b.Lenient || marked[0] != "public.a" {
		t.Fatalf("%v %v %v", got, a.Lenient, b.Lenient)
	}
	s.Forget("public.b")
	if got, _ = s.Committed(context.Background(), cce.PostgresPosition(500)); len(got) != 0 || !b.Lenient {
		t.Fatal("a forgotten table is not switched")
	}
}
