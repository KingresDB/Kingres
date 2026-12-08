// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"testing"
)

type fakeRotRecords struct {
	state  map[int64]RotationState
	marked []int64
}

func (f *fakeRotRecords) State(_ context.Context, id int64) (RotationState, error) {
	return f.state[id], nil
}
func (f *fakeRotRecords) MarkRotated(_ context.Context, id int64) error {
	f.marked = append(f.marked, id)
	return nil
}

type countingRun struct {
	run    *OutRun
	err    error
	opened int
}

func (o *countingRun) Open(context.Context, int64) (*OutRun, error) {
	o.opened++
	return o.run, o.err
}

func readyStates() []TableState {
	return []TableState{{Group: 0, Schema: "public", Name: "orders", State: 'r'}, {Group: 1, Schema: "public", Name: "orders", State: 'r'}, {Group: 1, Schema: "public", Name: "countries", State: 'r'}}
}

func TestTheRotationAfterTheCopyWaitsForEveryTableToBeReadyAndHappensOnce(t *testing.T) {
	ctx := context.Background()
	r, _, _, tg, rot, _ := rotatableRun(t)
	f := &countingRun{run: r}
	recs := &fakeRotRecords{state: map[int64]RotationState{7: {}}}
	rows := []TransferRow{{ID: 7, State: StateCopying}}

	// nothing listed yet, then a table that is still copying: not rotated
	for _, states := range [][]TableState{nil, append(readyStates()[:2:2], TableState{Group: 1, Schema: "public", Name: "countries", State: 'd'})} {
		tg.states = states
		got, err := RotateFinishedCopies(ctx, rows, recs, f)
		if err != nil || len(got) != 0 || rot.commits != 0 {
			t.Fatalf("rotated before the copy was over: %v %v", got, err)
		}
	}
	// a table that the groups are expected to publish and that the target does not list is not ready either
	tg.states = readyStates()[:2]
	if got, _ := RotateFinishedCopies(ctx, rows, recs, f); len(got) != 0 {
		t.Fatal("rotated with a table missing")
	}
	tg.states = readyStates()
	got, err := RotateFinishedCopies(ctx, rows, recs, f)
	if err != nil || len(got) != 1 || rot.commits != 1 || len(recs.marked) != 1 {
		t.Fatalf("%v %v commits %d marked %v", got, err, rot.commits, recs.marked)
	}
	// recorded: the next pass opens nothing
	recs.state[7] = RotationState{RotatedAfterCopy: true}
	opened := f.opened
	if got, _ := RotateFinishedCopies(ctx, rows, recs, f); len(got) != 0 || f.opened != opened {
		t.Fatal("a transfer that was rotated was looked at again")
	}
}

func TestTheRotationAfterTheCopyLeavesOtherStatesAndFailuresAlone(t *testing.T) {
	ctx := context.Background()
	r, _, _, tg, rot, _ := rotatableRun(t)
	tg.states = readyStates()
	f := &countingRun{run: r}
	recs := &fakeRotRecords{state: map[int64]RotationState{}}
	for _, st := range []string{StatePaused, StatePreparing, StateCutover, StateAbandoning, StateBroken} {
		if got, _ := RotateFinishedCopies(ctx, []TransferRow{{ID: 7, State: st}}, recs, f); len(got) != 0 || f.opened != 0 {
			t.Fatalf("a transfer in %s was rotated", st)
		}
	}
	rot.failOn = "commit"
	got, err := RotateFinishedCopies(ctx, []TransferRow{{ID: 7, State: StateStreaming}}, recs, f)
	if err == nil || len(got) != 0 || len(recs.marked) != 0 {
		t.Fatalf("a failed rotation was recorded as done: %v %v %v", got, err, recs.marked)
	}
	f.err = errors.New("credential_missing")
	if _, err := RotateFinishedCopies(ctx, []TransferRow{{ID: 8, State: StateCopying}}, recs, f); err == nil {
		t.Fatal("a run that cannot be built was not reported")
	}
}

// A pass that finds the password rotated already (a hand rotation, or a pass whose mark was lost) only marks it; it never rotates a second time (review L5).
func TestTheRotationAfterTheCopyNeverRotatesATransferThatIsAtAHigherGeneration(t *testing.T) {
	ctx := context.Background()
	r, _, _, tg, rot, _ := rotatableRun(t)
	tg.states = readyStates()
	f := &countingRun{run: r}
	recs := &fakeRotRecords{state: map[int64]RotationState{7: {RoleGen: 2}}}
	got, err := RotateFinishedCopies(ctx, []TransferRow{{ID: 7, State: StateStreaming}}, recs, f)
	if err != nil || len(got) != 0 || rot.begins != 0 || f.opened != 0 || len(recs.marked) != 1 {
		t.Fatalf("%v %v begins %d opened %d marked %v", got, err, rot.begins, f.opened, recs.marked)
	}
}
