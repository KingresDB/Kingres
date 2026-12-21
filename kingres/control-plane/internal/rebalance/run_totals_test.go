// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package rebalance

import (
	"context"
	"testing"
)

// settlingCluster makes a planned move unnecessary once another move has been made: the moves of the first database
// balance the servers, so the plan made after them does not list the moves of the second one (issue 110).
type settlingCluster struct {
	*fakeCluster
}

func (s settlingCluster) RunMove(ctx context.Context, m Move, mark int64) error {
	if err := s.fakeCluster.RunMove(ctx, m, mark); err != nil {
		return err
	}
	s.mu.Lock()
	s.target[1] = s.owner[1]
	s.mu.Unlock()
	return nil
}

// A run whose later plan drops a planned move must not report the dropped move as planned and never accounted for:
// movesTotal is what was done, failed or skipped.
func TestTotalsCountOnlyWhatTheRunAccountsFor(t *testing.T) {
	c := newCluster(map[int32]int32{0: 1, 1: 1, 2: 1}, map[int32]int32{0: 3, 1: 3, 2: 3})
	r := &memRows{}
	_, _ = r.CreateRun(context.Background(), Options{}, nil)
	l := testLoop(settlingCluster{c}, r)
	if err := l.Moves(ctxWithFence(), Options{}); err != nil {
		t.Fatal(err)
	}
	moves, _ := r.Moves(context.Background())
	run, _ := r.Run(context.Background())
	acc := len(Current(moves))
	if acc != 2 {
		t.Fatalf("expected 2 moves made, got %d", acc)
	}
	if run.Planned != acc {
		t.Errorf("planned = %d but only %d moves are done, failed or skipped", run.Planned, acc)
	}
}

// The moves of a database planned first are carried into the load of the databases planned after it, on the nodes the
// groups run on, so that a scale-out of two databases is not planned twice for the same servers (issue 110).
func TestCarryLoadMovesTheLoadOfEarlierMoves(t *testing.T) {
	nodes := &nodeMap{
		nodeOf:  map[string]map[int32]string{"a": {1: "h1:5432", 2: "h2:5432"}, "b": {1: "h2:5432", 2: "h1:5432"}},
		groupAt: map[string]map[string]int32{"a": {"h1:5432": 1, "h2:5432": 2}, "b": {"h2:5432": 1, "h1:5432": 2}},
	}
	extra := map[string]map[string]float64{"a": {}, "b": {"1": 8, "2": 8}}
	moves := []Move{{Database: "a", From: 1, To: 2, Cost: 1}, {Database: "a", From: 1, To: 2}}
	carryLoad(extra, nodes, []string{"b"}, "a", moves)
	// a moves two buckets from h1 to h2: in b, h1 is group 2 and h2 is group 1
	if extra["b"]["2"] != 6 || extra["b"]["1"] != 10 {
		t.Errorf("extra load of b = %v", extra["b"])
	}
	carryLoad(nil, nil, []string{"b"}, "a", moves)
}
