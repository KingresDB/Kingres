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
