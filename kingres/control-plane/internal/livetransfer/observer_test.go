// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"testing"
)

type fakeMover struct {
	moved []string
	deny  bool
	err   error
}

func (m *fakeMover) Move(_ context.Context, id int64, from, to string) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	if m.deny {
		return false, nil
	}
	m.moved = append(m.moved, from+">"+to)
	return true, nil
}

func TestTheObserverMovesACopyingTransferToStreamingOnlyWhenEveryTableIsReady(t *testing.T) {
	ctx := context.Background()
	r, _, _, tg, _, _ := rotatableRun(t)
	f := &countingRun{run: r}
	mv := &fakeMover{}
	rows := []TransferRow{{ID: 7, State: StateCopying}}
	for _, states := range [][]TableState{nil, append(readyStates()[:2:2], TableState{Group: 1, Schema: "public", Name: "countries", State: 'd'}), readyStates()[:2]} {
		tg.states = states
		if got, err := StreamFinishedCopies(ctx, rows, mv, f); err != nil || len(got) != 0 || len(mv.moved) != 0 {
			t.Fatalf("moved before the copy was over: %v %v %v", got, err, mv.moved)
		}
	}
	tg.states = readyStates()
	got, err := StreamFinishedCopies(ctx, rows, mv, f)
	if err != nil || len(got) != 1 || len(mv.moved) != 1 || mv.moved[0] != "copying>streaming" {
		t.Fatalf("%v %v %v", got, err, mv.moved)
	}
}

func TestTheObserverLeavesOtherStatesAndFailuresAlone(t *testing.T) {
	ctx := context.Background()
	r, _, _, tg, _, _ := rotatableRun(t)
	tg.states = readyStates()
	f := &countingRun{run: r}
	mv := &fakeMover{}
	for _, st := range []string{StatePaused, StatePreparing, StateStreaming, StateCutover, StateAbandoning, StateBroken} {
		if got, _ := StreamFinishedCopies(ctx, []TransferRow{{ID: 7, State: st}}, mv, f); len(got) != 0 || f.opened != 0 {
			t.Fatalf("a transfer in %s was looked at", st)
		}
	}
	// the state changed between the read and the write: nothing is reported as moved
	mv.deny = true
	if got, err := StreamFinishedCopies(ctx, []TransferRow{{ID: 7, State: StateCopying}}, mv, f); err != nil || len(got) != 0 {
		t.Fatalf("a state that had changed was reported as moved: %v %v", got, err)
	}
	mv.deny, mv.err = false, errors.New("write failed")
	if got, err := StreamFinishedCopies(ctx, []TransferRow{{ID: 7, State: StateCopying}}, mv, f); err == nil || len(got) != 0 {
		t.Fatalf("a failed write was not reported: %v %v", got, err)
	}
	mv.err = nil
	f.err = errors.New("credential_missing")
	if _, err := StreamFinishedCopies(ctx, []TransferRow{{ID: 8, State: StateCopying}}, mv, f); err == nil {
		t.Fatal("a run that cannot be built was not reported")
	}
}
