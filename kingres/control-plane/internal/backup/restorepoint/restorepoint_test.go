// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restorepoint

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// clock is a clock that Sleep moves.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }
func (c *clock) sleep(_ context.Context, d time.Duration) error {
	c.t = c.t.Add(d)
	return nil
}

type fakeSession struct {
	calls     []string
	moves     [][]Move // one answer per call of Moves; the last one repeats
	nMoves    int
	nodes     []Node
	createErr error
	factsErr  error
	switchErr error
	version   int64
}

func (f *fakeSession) MapVersion(context.Context) (int64, error) {
	f.calls = append(f.calls, "version")
	return f.version, nil
}

func (f *fakeSession) Moves(context.Context) ([]Move, error) {
	f.calls = append(f.calls, "moves")
	if len(f.moves) == 0 {
		return nil, nil
	}
	i := f.nMoves
	if i >= len(f.moves) {
		i = len(f.moves) - 1
	}
	f.nMoves++
	return f.moves[i], nil
}

func (f *fakeSession) Create(_ context.Context, name string, budget time.Duration) ([]Node, error) {
	f.calls = append(f.calls, "create:"+name)
	return append([]Node(nil), f.nodes...), f.createErr
}

func (f *fakeSession) Facts(_ context.Context, id int) (Facts, error) {
	f.calls = append(f.calls, "facts")
	return Facts{Timeline: 2, Prepared: id}, f.factsErr
}

func (f *fakeSession) SwitchWAL(context.Context, int) error {
	f.calls = append(f.calls, "switch")
	return f.switchErr
}

type fakeArchive struct {
	after int // the segment arrives at the n-th question
	asked int
	err   error
}

func (a *fakeArchive) Archived(context.Context, int, int, string) (bool, error) {
	a.asked++
	return a.asked > a.after, a.err
}

type fakeRecorder struct{ got []Point }

func (r *fakeRecorder) Record(_ context.Context, p Point) error { r.got = append(r.got, p); return nil }

type fakeGate struct {
	busy     int // refuse this many times
	entered  int
	released []time.Duration
	capped   bool
}

func (g *fakeGate) Enter(context.Context, string, time.Duration) (func(context.Context, time.Duration) error, error) {
	if g.busy > 0 {
		g.busy--
		if g.capped {
			return nil, ErrGateCapped
		}
		return nil, ErrGateBusy
	}
	g.entered++
	return func(_ context.Context, held time.Duration) error { g.released = append(g.released, held); return nil }, nil
}

func newTaker(s *fakeSession, a *fakeArchive, g *fakeGate, groups ...int) (*Taker, *fakeRecorder, *clock) {
	c := &clock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	r := &fakeRecorder{}
	return &Taker{Session: s, Archive: a, Recorder: r, Gate: g, Groups: func(context.Context) ([]int, error) { return groups, nil }, ClusterID: "c1", Now: c.now, Sleep: c.sleep}, r, c
}

var cfg = Settings{WaitForMoves: 30 * time.Second, Barrier: 10 * time.Second, ArchiveWait: 20 * time.Second, PollEvery: time.Second}

func twoNodes() []Node {
	return []Node{{NodeID: 2, GroupID: 1, RestoreLSN: "0/5000028"}, {NodeID: 1, GroupID: 0, RestoreLSN: "0/4000028"}}
}

func TestAPointIsTakenFromEveryPrimaryAndRecordedOnceItsWALHasArrived(t *testing.T) {
	s := &fakeSession{nodes: twoNodes(), version: 7, moves: [][]Move{nil, {{ID: 5, Phase: "copying"}}}}
	a := &fakeArchive{after: 3}
	g := &fakeGate{}
	tk, rec, _ := newTaker(s, a, g, 0, 1)
	p, err := tk.Take(context.Background(), "beforeRun", 0, 1, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "taken" || len(rec.got) != 1 || rec.got[0].State != "taken" {
		t.Fatalf("%+v %+v", p, rec.got)
	}
	if !strings.HasPrefix(p.Name, "kingres-rp-c1-20261201T120000Z-1") || len(p.Name) > 63 {
		t.Fatalf("the name %q", p.Name)
	}
	if p.MapVersion != 7 || len(p.Nodes) != 2 || p.Nodes[0].NodeID != 1 || p.Nodes[1].NodeID != 2 {
		t.Fatalf("the nodes are in order and the map version is read: %+v", p)
	}
	for _, n := range p.Nodes {
		if n.Timeline != 2 || !n.WALArrived {
			t.Fatalf("the timeline and the arrival of the WAL are recorded per node: %+v", n)
		}
	}
	if p.Prepared[1] != 1 || p.Prepared[2] != 2 || len(p.Moves) != 1 || p.Moves[0].Phase != "copying" {
		t.Fatalf("the prepared transactions and the moves at the point: %+v %+v", p.Prepared, p.Moves)
	}
	if g.entered != 1 || len(g.released) != 1 {
		t.Fatalf("the gate: %+v", g)
	}
	// the WAL is switched on every primary before it is waited for, and the point is not recorded before it arrived
	joined := strings.Join(s.calls, ",")
	if strings.Count(joined, "switch") != 2 || a.asked < 4 {
		t.Fatalf("%s, asked %d times", joined, a.asked)
	}
}

func TestABucketMoveInItsSwitchIsWaitedForAndThenRefusesThePoint(t *testing.T) {
	// the move leaves its switch after two looks: the point is taken
	s := &fakeSession{nodes: twoNodes(), moves: [][]Move{{{ID: 1, Phase: "switching"}}, {{ID: 1, Phase: "switching"}}, {{ID: 1, Phase: "cleaning"}}}}
	tk, _, _ := newTaker(s, &fakeArchive{}, &fakeGate{}, 0, 1)
	if _, err := tk.Take(context.Background(), "manual", 0, 1, cfg); err != nil {
		t.Fatal(err)
	}
	// a move that stays: the point ends with moves_switching, nothing was created, the barrier was never touched
	s = &fakeSession{nodes: twoNodes(), moves: [][]Move{{{ID: 1, Phase: "switching"}}}}
	g := &fakeGate{}
	tk, rec, c := newTaker(s, &fakeArchive{}, g, 0, 1)
	start := c.t
	_, err := tk.Take(context.Background(), "manual", 0, 1, cfg)
	if !errors.Is(err, ErrMovesSwitching) {
		t.Fatalf("%v", err)
	}
	if c.t.Sub(start) < cfg.WaitForMoves || g.entered != 0 || len(rec.got) != 0 || strings.Contains(strings.Join(s.calls, ","), "create") {
		t.Fatalf("waited %s, gate %d, recorded %d, calls %v", c.t.Sub(start), g.entered, len(rec.got), s.calls)
	}
}

func TestAPointThatSomePrimaryDidNotReturnIsNeverUsable(t *testing.T) {
	s := &fakeSession{nodes: []Node{{NodeID: 1, GroupID: 0, RestoreLSN: "0/4000028"}}}
	a := &fakeArchive{}
	tk, rec, _ := newTaker(s, a, &fakeGate{}, 0, 1)
	p, err := tk.Take(context.Background(), "manual", 0, 1, cfg)
	if !errors.Is(err, ErrIncomplete) || !strings.Contains(err.Error(), "group 1") {
		t.Fatalf("%v", err)
	}
	if p.State != "failed" || len(rec.got) != 1 || rec.got[0].State != "failed" || a.asked != 0 {
		t.Fatalf("a partial answer is recorded as failed and its WAL is not even waited for: %+v asked %d", rec.got, a.asked)
	}
}

func TestAPointWhoseWALNeverArrivesFailsAndSaysWhichGroup(t *testing.T) {
	s := &fakeSession{nodes: twoNodes()}
	tk, rec, c := newTaker(s, &fakeArchive{after: 1 << 30}, &fakeGate{}, 0, 1)
	start := c.t
	p, err := tk.Take(context.Background(), "manual", 0, 1, cfg)
	if !errors.Is(err, ErrNotArchived) || !strings.Contains(err.Error(), "[0 1]") {
		t.Fatalf("%v", err)
	}
	if c.t.Sub(start) < cfg.ArchiveWait || p.State != "failed" || len(rec.got) != 1 || rec.got[0].State != "failed" {
		t.Fatalf("%s %+v %+v", c.t.Sub(start), p, rec.got)
	}
}

func TestTheGateIsLoweredOnEveryWayOut(t *testing.T) {
	s := &fakeSession{createErr: errors.New("the barrier did not hold")}
	g := &fakeGate{}
	tk, rec, _ := newTaker(s, &fakeArchive{}, g, 0)
	_, err := tk.Take(context.Background(), "manual", 0, 1, cfg)
	if err == nil || !strings.Contains(err.Error(), "create_restore_point") {
		t.Fatalf("%v", err)
	}
	if g.entered != 1 || len(g.released) != 1 || len(rec.got) != 0 {
		t.Fatalf("a failed call left the gate up or recorded a point: %+v %d", g, len(rec.got))
	}
}

func TestACallerWaitsForTheGateAndGivesUpWhenItStaysBusy(t *testing.T) {
	// busy for three looks, then free; the wait is reported
	s := &fakeSession{nodes: twoNodes()}
	g := &fakeGate{busy: 3, capped: true}
	tk, _, _ := newTaker(s, &fakeArchive{}, g, 0, 1)
	p, err := tk.Take(context.Background(), "manual", 0, 1, cfg)
	if err != nil || p.Waited < 3*time.Second {
		t.Fatalf("%v waited %s", err, p.Waited)
	}
	// busy for ever: the point gives up with the gate's own error, having created nothing
	s = &fakeSession{nodes: twoNodes()}
	g = &fakeGate{busy: 1 << 30}
	tk, _, _ = newTaker(s, &fakeArchive{}, g, 0, 1)
	if _, err := tk.Take(context.Background(), "manual", 0, 1, cfg); !errors.Is(err, ErrGateBusy) || strings.Contains(strings.Join(s.calls, ","), "create") {
		t.Fatalf("%v %v", err, s.calls)
	}
}

func TestTheNamesOfTwoPointsAreDifferent(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	a, b := Name("c1", at, 1), Name("c1", at, 2)
	c := Name("c2", at, 1)
	if a == b || a == c || len(Name(strings.Repeat("x", 80), at, 12345)) > 63 {
		t.Fatalf("%s %s %s", a, b, c)
	}
}
