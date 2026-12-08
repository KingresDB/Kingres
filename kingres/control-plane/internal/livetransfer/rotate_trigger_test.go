// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeRotRecords struct {
	state  map[int64]RotationState
	marked []int64
	// beforeMark runs when a pass is about to mark: a hand rotation that moves the generation in the meantime
	beforeMark func(id int64)
}

func (f *fakeRotRecords) State(_ context.Context, id int64) (RotationState, error) {
	return f.state[id], nil
}
func (f *fakeRotRecords) MarkRotated(_ context.Context, id int64, gen int) error {
	if f.beforeMark != nil {
		f.beforeMark(id)
	}
	// compare-and-set like the record: a transfer that is at another generation is not marked
	cur := f.state[id].RoleGen
	if cur < 1 {
		cur = 1
	}
	if cur == gen {
		f.marked = append(f.marked, id)
	}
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
	// the rotation moves the record to generation 2 before the mark is written
	recs.beforeMark = func(id int64) { recs.state[id] = RotationState{RoleGen: 2} }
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
	if err != nil || len(got) != 0 || rot.begins != 0 || len(recs.marked) != 1 {
		t.Fatalf("%v %v begins %d opened %d marked %v", got, err, rot.begins, f.opened, recs.marked)
	}
}

// A rotation whose old role could not be dropped is not marked: every later pass drops the stale role again, and the transfer is marked only when none is left (review M1).
func TestTheRotationAfterTheCopyDropsAStaleRoleOnEveryPassUntilItIsGone(t *testing.T) {
	ctx := context.Background()
	r, j, s, _, _, log := rotatableRun(t)
	s.failOn = `DROP ROLE "kingres_xfer_7"`
	if err := r.Rotate(ctx); !errors.Is(err, ErrOldRoleStays) {
		t.Fatalf("%v", err)
	}
	f := &countingRun{run: r}
	recs := &fakeRotRecords{state: map[int64]RotationState{7: {RoleGen: 2}}}
	rows := []TransferRow{{ID: 7, State: StateStreaming}}
	for pass := 0; pass < 2; pass++ {
		if _, err := RotateFinishedCopies(ctx, rows, recs, f); !errors.Is(err, ErrOldRoleStays) || len(recs.marked) != 0 {
			t.Fatalf("pass %d: a stale role that stays was marked or not reported: %v %v", pass, err, recs.marked)
		}
	}
	*log = (*log)[:0]
	s.failOn = ""
	if _, err := RotateFinishedCopies(ctx, rows, recs, f); err != nil || len(recs.marked) != 1 {
		t.Fatalf("%v %v", err, recs.marked)
	}
	if all := strings.Join(*log, "\n"); !strings.Contains(all, `DROP ROLE "kingres_xfer_7"`) || strings.Contains(all, `DROP ROLE "kingres_xfer_7_r2"`) {
		t.Fatalf("the stale role was not dropped, or the role in use was:\n%s", all)
	}
	for _, o := range j.objs {
		if o.Kind == KindRole && o.Name == "kingres_xfer_7" && o.State != ObjDropped {
			t.Error("the stale role is not marked dropped")
		}
	}
	// nothing is left: a later pass drops nothing
	recs.marked = nil
	*log = (*log)[:0]
	_, _ = RotateFinishedCopies(ctx, rows, recs, f)
	if strings.Contains(strings.Join(*log, "\n"), "DROP ROLE") {
		t.Error("a role that is gone was dropped again")
	}
}

// A login that cannot be shut is not ignored: the error says so, the drop is still tried, and the next pass shuts it again (review M1).
func TestAnOldRoleThatCannotBeDroppedKeepsItsLoginShutAndSaysWhenItCannot(t *testing.T) {
	ctx := context.Background()
	r, _, s, _, _, log := rotatableRun(t)
	s.failOn = "NOLOGIN"
	if err := r.Rotate(ctx); err != nil {
		t.Fatalf("the drop worked, so the failed shut of the login does not matter: %v", err)
	}
	if !strings.Contains(strings.Join(*log, "\n"), "NOLOGIN PASSWORD NULL") {
		t.Error("the login was not shut together with its password")
	}
	r2, j2, s2, _, _, _ := rotatableRun(t)
	objs, _ := j2.Objects(ctx)
	s2.failOn = `"kingres_xfer_7"` // both the NOLOGIN and the DROP of the old role fail
	err := r2.dropRoles(ctx, r2.staleRoles(objs, 2))
	if !errors.Is(err, ErrOldRoleStays) || !strings.Contains(err.Error(), "login") {
		t.Fatalf("the open login was not reported: %v", err)
	}
}

// The keeper pass that began before a hand rotation moved the record on must not mark it (review of ADR 0077 follow-up): the mark is a compare-and-set on the generation.
func TestAStaleKeeperPassDoesNotMarkATransferThatAHandRotationMovedOn(t *testing.T) {
	ctx := context.Background()
	r, _, _, _, _, _ := rotatableRun(t)
	f := &countingRun{run: r}
	recs := &fakeRotRecords{state: map[int64]RotationState{7: {RoleGen: 2}}}
	recs.beforeMark = func(id int64) { recs.state[id] = RotationState{RoleGen: 3} }
	if _, err := RotateFinishedCopies(ctx, []TransferRow{{ID: 7, State: StateStreaming}}, recs, f); err != nil || len(recs.marked) != 0 {
		t.Fatalf("a pass that saw generation 2 marked a transfer at generation 3: %v %v", err, recs.marked)
	}
}
