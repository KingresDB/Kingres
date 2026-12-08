// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeRotator struct {
	log     *[]string
	begins  int
	commits int
	failOn  string
}

func (f *fakeRotator) Begin(_ context.Context, gen int) (string, error) {
	if f.failOn == "stale" {
		return "", ErrRotationStale
	}
	f.begins++
	*f.log = append(*f.log, "begin")
	if f.failOn == "begin" {
		return "", errors.New("store down")
	}
	return "new-password-gen", nil
}
func (f *fakeRotator) Commit(_ context.Context, gen int) error {
	f.commits++
	*f.log = append(*f.log, "commit")
	if f.failOn == "commit" {
		return errors.New("record down")
	}
	return nil
}

// rotatableRun is a run that has made its roles (the journal has the base role created on both groups).
func rotatableRun(t *testing.T) (*OutRun, *fakeJournal, *fakeSource, *fakeTarget, *fakeRotator, *[]string) {
	t.Helper()
	r, j, s, tg, log := newRun()
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	*log = (*log)[:0]
	tg.secret = 0
	rot := &fakeRotator{log: log}
	r.Rotation = rot
	r.MakeVerifier = func(string) (string, error) { return verifier, nil }
	return r, j, s, tg, rot, log
}

func TestRotateMakesTheNewRoleMovesEverySubscriptionThenSwitchesThenDropsTheOld(t *testing.T) {
	r, j, _, tg, rot, log := rotatableRun(t)
	if err := r.Rotate(context.Background()); err != nil {
		t.Fatal(err)
	}
	create := index(*log, `CREATE ROLE "kingres_xfer_7_r2"`)
	alter := index(*log, "ALTER SUBSCRIPTION")
	commit := index(*log, "commit")
	disable := index(*log, `ALTER ROLE "kingres_xfer_7" NOLOGIN`)
	drop := index(*log, `DROP ROLE "kingres_xfer_7"`)
	if !(0 <= create && create < alter && alter < commit && commit < disable && disable < drop) {
		t.Fatalf("order create %d alter %d commit %d disable %d drop %d:\n%s", create, alter, commit, disable, drop, strings.Join(*log, "\n"))
	}
	if n := strings.Count(strings.Join(*log, "\n"), "ALTER SUBSCRIPTION"); n != 2 {
		t.Errorf("%d subscriptions were moved, want 2", n)
	}
	if tg.secret != 2 {
		t.Errorf("%d statements with the password ran on a session of their own, want 2", tg.secret)
	}
	if r.RoleGen != 2 || r.Password != "new-password-gen" {
		t.Errorf("the run still holds the old generation: %d", r.RoleGen)
	}
	for _, o := range j.objs {
		if o.Kind == KindRole && o.Name == "kingres_xfer_7" && o.State != ObjDropped {
			t.Errorf("the old role is not marked dropped: %+v", o)
		}
		if o.Kind == KindRole && o.Name == "kingres_xfer_7_r2" && o.State != ObjCreated {
			t.Errorf("the new role is not recorded: %+v", o)
		}
	}
	if rot.commits != 1 {
		t.Errorf("commits %d", rot.commits)
	}
}

func TestRotateRefusedWithoutTheTargetChangesNothing(t *testing.T) {
	r, _, _, tg, rot, log := rotatableRun(t)
	tg.down = true
	tg.qerr = errors.New("down")
	err := r.Rotate(context.Background())
	if !errors.Is(err, ErrTargetUnreachable) {
		t.Fatalf("%v", err)
	}
	if len(*log) != 0 || rot.begins != 0 {
		t.Fatalf("something was done: %v", *log)
	}
}

func TestRotateThatFailsToMoveASubscriptionNeverSwitchesOrDrops(t *testing.T) {
	r, _, _, tg, rot, log := rotatableRun(t)
	tg.failOn = "ALTER SUBSCRIPTION"
	if err := r.Rotate(context.Background()); err == nil {
		t.Fatal("no error")
	}
	all := strings.Join(*log, "\n")
	if rot.commits != 0 || strings.Contains(all, "NOLOGIN") || strings.Contains(all, "DROP ROLE") {
		t.Fatalf("the old role was given up before every subscription moved:\n%s", all)
	}
	// the run goes on from where it stopped, and the password is the one of the first call
	tg.failOn = ""
	*log = (*log)[:0]
	if err := r.Rotate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rot.begins != 2 || !strings.Contains(strings.Join(*log, ""), `ELSE ALTER ROLE "kingres_xfer_7_r2"`) {
		t.Errorf("the resume did not set the role again: %v", *log)
	}
	if rot.commits != 1 {
		t.Errorf("commits %d", rot.commits)
	}
}

func TestRotateNeverDropsTheOldRoleWhenTheSwitchFails(t *testing.T) {
	r, _, _, _, rot, log := rotatableRun(t)
	rot.failOn = "commit"
	if err := r.Rotate(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if strings.Contains(strings.Join(*log, "\n"), "DROP ROLE") {
		t.Fatal("the old role was dropped although the record still names it")
	}
}

func TestRotateAfterACrashBetweenTheSwitchAndTheDropOnlyDrops(t *testing.T) {
	r, j, _, _, rot, log := rotatableRun(t)
	if err := r.Rotate(context.Background()); err != nil {
		t.Fatal(err)
	}
	// the crash: the record says generation 2, the old role is back in the journal as created
	for i := range j.objs {
		if j.objs[i].Kind == KindRole && j.objs[i].Name == "kingres_xfer_7" {
			j.objs[i].State = ObjCreated
		}
	}
	r.RoleGen = 2
	*log = (*log)[:0]
	begins := rot.begins
	if err := r.Rotate(context.Background()); !errors.Is(err, ErrOldRoleRemoved) {
		t.Fatal(err)
	}
	all := strings.Join(*log, "\n")
	if rot.begins != begins || strings.Contains(all, "CREATE ROLE") || strings.Contains(all, "ALTER SUBSCRIPTION") || !strings.Contains(all, `DROP ROLE "kingres_xfer_7"`) {
		t.Fatalf("a resumed rotation did more than the drop:\n%s", all)
	}
	if strings.Contains(all, `DROP ROLE "kingres_xfer_7_r2"`) {
		t.Fatal("the role in use was dropped")
	}
}

func TestTeardownAfterARotationDropsEveryRoleAndNeverTheMissingOne(t *testing.T) {
	r, _, _, _, _, log := rotatableRun(t)
	if err := r.Rotate(context.Background()); err != nil {
		t.Fatal(err)
	}
	*log = (*log)[:0]
	rem, err := r.Teardown(context.Background(), TeardownOptions{})
	if err != nil || !rem.Empty() {
		t.Fatalf("%v %+v", err, rem)
	}
	all := strings.Join(*log, "\n")
	if !strings.Contains(all, `DROP ROLE "kingres_xfer_7_r2"`) || !strings.Contains(all, "DROP PUBLICATION IF EXISTS") {
		t.Fatalf("the roles and the publication are not dropped:\n%s", all)
	}
	if strings.Contains(all, "DROP ROLE IF EXISTS") {
		t.Fatalf("the single-role form was used for a rotated transfer:\n%s", all)
	}
}

func TestRoleNamesOfTheGenerations(t *testing.T) {
	for gen, want := range map[int]string{0: "kingres_xfer_7", 1: "kingres_xfer_7", 2: "kingres_xfer_7_r2", 12: "kingres_xfer_7_r12"} {
		got, err := RoleNameGen(7, gen)
		if err != nil || got != want || !ValidRoleName(got) || roleGenOf(got) != max(gen, 1) {
			t.Errorf("gen %d: %q %v", gen, got, err)
		}
	}
	for _, bad := range []string{"", "kingres_xfer_7; DROP", "kingres_xfer_7_r", "postgres", "kingres_xfer_7_r2x"} {
		if ValidRoleName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := DropRoleSafe(7, "kingres_xfer_8", "app"); err == nil {
		t.Error("the role of another transfer was accepted")
	}
	if _, err := CreateRole(RoleSpec{ID: 7, Role: "postgres", Database: "app", SCRAMVerifier: verifier, ConnLimit: 1, ValidUntil: time.Now()}); err == nil {
		t.Error("a role that is not the transfer's was made")
	}
}

// A run that was opened before another run rotated the transfer is refused at Begin, before it touches a role or a subscription (review M1).
func TestRotateOfAStaleRunTouchesNothing(t *testing.T) {
	r, _, _, _, rot, log := rotatableRun(t)
	rot.failOn = "stale"
	if err := r.Rotate(context.Background()); !errors.Is(err, ErrRotationStale) {
		t.Fatalf("%v", err)
	}
	all := strings.Join(*log, "\n")
	if strings.Contains(all, "ROLE") || strings.Contains(all, "ALTER SUBSCRIPTION") || rot.commits != 0 {
		t.Fatalf("a stale run changed something:\n%s", all)
	}
}

// A rotation checks the state of the transfer before each phase; an abandon that has begun stops it before it makes a role or moves a subscription (review M7).
func TestRotateStopsWhenTheTransferIsNoLongerRotatable(t *testing.T) {
	for _, stopAt := range []int{1, 2, 3} {
		r, _, _, _, rot, log := rotatableRun(t)
		calls := 0
		r.MayRotate = func(context.Context) error {
			calls++
			if calls >= stopAt {
				return ErrNotRotatable
			}
			return nil
		}
		if err := r.Rotate(context.Background()); !errors.Is(err, ErrNotRotatable) {
			t.Fatalf("stop at %d: %v", stopAt, err)
		}
		all := strings.Join(*log, "\n")
		switch stopAt {
		case 1:
			if all != "" {
				t.Errorf("work was done before the first check: %s", all)
			}
		case 2:
			if strings.Contains(all, "ALTER SUBSCRIPTION") {
				t.Errorf("a subscription was moved after the stop")
			}
		case 3:
			if rot.commits != 0 || strings.Contains(all, "NOLOGIN") {
				t.Errorf("the switch or the drop happened after the stop")
			}
		}
	}
}

func TestARotationWhoseOldRoleCannotBeDroppedYetSaysSoAndIsDone(t *testing.T) {
	r, j, s, _, _, log := rotatableRun(t)
	s.failOn = `DROP ROLE "kingres_xfer_7"`
	err := r.Rotate(context.Background())
	if !errors.Is(err, ErrOldRoleStays) {
		t.Fatalf("%v", err)
	}
	if r.RoleGen != 2 {
		t.Errorf("the switch to the new role was not kept: %d (%s)", r.RoleGen, strings.Join(*log, "\n"))
	}
	for _, o := range j.objs {
		if o.Kind == KindRole && o.Name == "kingres_xfer_7" && o.State == ObjDropped {
			t.Error("the old role is marked dropped although the drop failed")
		}
	}
}
