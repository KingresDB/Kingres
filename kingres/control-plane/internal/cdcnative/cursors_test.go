// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

func TestCursorLogAnswersUpToTheCommittedOrder(t *testing.T) {
	var l CursorLog
	o := func(n uint64) []byte { return cce.LSNOrder(n) }
	l.Record(o(10), Cursors{Keys: map[string][]string{"a": {"5"}}})
	l.Record(o(20), Cursors{Keys: map[string][]string{"a": {"9"}}})
	l.Record(o(30), Cursors{Done: []string{"a"}})
	if _, ok := l.At(o(9)); ok {
		t.Fatal("a record above the committed order was given")
	}
	c, ok := l.At(o(25))
	if !ok || c.Keys["a"][0] != "9" {
		t.Fatalf("at 25: %+v %v (the newest record at or below it is the one of 20)", c, ok)
	}
	if _, ok := l.At(o(25)); ok {
		t.Fatal("a record that was given is given again")
	}
	c, ok = l.At(o(30))
	if !ok || !c.IsDone("a") {
		t.Fatalf("at 30: %+v %v", c, ok)
	}
}

func TestCursorsRoundTrip(t *testing.T) {
	c := Cursors{Keys: map[string][]string{"public.t": {"1", "x"}}, Done: []string{"public.u"}}
	back, err := ParseCursors(c.JSON())
	if err != nil || back.Keys["public.t"][1] != "x" || !back.IsDone("public.u") {
		t.Fatalf("%+v %v", back, err)
	}
	if z, err := ParseCursors([]byte("null")); err != nil || len(z.Keys) != 0 {
		t.Fatalf("null: %+v %v", z, err)
	}
}

func TestFenceLastCarriesTheCursorsOnlyWhenThereAreSome(t *testing.T) {
	var l CursorLog
	s := MirrorStore{MirrorID: 7, Log: &l}
	prev := applier.Progress{Position: cce.PostgresPosition(5), Term: 1}
	next := applier.Progress{Position: cce.PostgresPosition(50), Term: 1, Seq: 1}
	if q, _ := s.FenceLast(prev, next); strings.Contains(q, "snapshot_cursors") {
		t.Fatal("no chunk was committed, the cursors are not written")
	}
	l.Record(cce.LSNOrder(40), Cursors{Keys: map[string][]string{"public.t": {"3"}}})
	q, args := s.FenceLast(prev, next)
	if !strings.Contains(q, "snapshot_cursors = $8::jsonb") || !strings.Contains(args[7].(string), `"public.t":["3"]`) {
		t.Fatalf("%s %v", q, args)
	}
}

func TestMergerResumeAndRestart(t *testing.T) {
	m := &Merger{Marks: noMarks{}, Resume: Cursors{Keys: map[string][]string{"s.b": {"7"}}, Done: []string{"s.a"}}}
	if err := m.Start(t.Context(), []string{"s.a", "s.b", "s.c"}); err != nil {
		t.Fatal(err)
	}
	if len(m.queue) != 2 || m.queue[0] != "s.b" || m.cursor["s.b"][0] != "7" {
		t.Fatalf("queue %v cursor %v", m.queue, m.cursor)
	}
	m.Restart("s.b")
	if _, ok := m.cursor["s.b"]; ok {
		t.Fatal("the cursor of a restarted table is kept")
	}
	m.Restart("s.a")
	if len(m.queue) != 3 || m.queue[2] != "s.a" || m.snapshotCursors().IsDone("s.a") {
		t.Fatalf("queue %v cursors %+v", m.queue, m.snapshotCursors())
	}
}

type noMarks struct{}

func (noMarks) Emit(_ context.Context, _ Mark) (uint64, error) { return 0, nil }

func TestCursorsForgetATable(t *testing.T) {
	c := Cursors{Keys: map[string][]string{"app.a": {"5"}, "app.b": {"9"}}, Done: []string{"app.a", "app.c"}}
	c.Forget("app.a", "app.zz")
	if _, ok := c.Keys["app.a"]; ok || len(c.Keys) != 1 || len(c.Done) != 1 || c.Done[0] != "app.c" {
		t.Fatalf("%+v", c)
	}
	var empty Cursors
	empty.Forget("x") // nothing recorded: nothing happens
}
