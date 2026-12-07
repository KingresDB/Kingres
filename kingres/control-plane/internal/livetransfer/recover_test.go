// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func state(j *fakeJournal, kind string, group int) string {
	for _, o := range j.objs {
		if o.Kind == kind && o.Group == group && o.Side == SideSource {
			return o.State
		}
	}
	return ""
}

// A crash between making an object and marking it leaves the object on the server and "planned" in the record. The fake source logs a
// statement before it fails, which is exactly that.
func TestRecoverAdoptsWhatACrashLeftAndPrepareGoesOn(t *testing.T) {
	r, j, s, _, log := newRun()
	s.failOn = "CREATE PUBLICATION"
	if err := r.Prepare(context.Background()); err == nil {
		t.Fatal("no failure")
	}
	if state(j, KindPublication, 0) != ObjPlanned {
		t.Fatalf("%s", state(j, KindPublication, 0))
	}
	s.failOn = ""
	rec, err := r.Recover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Adopted) != 1 || rec.Adopted[0] != "group 0: publication kingres_xfer_7" || len(rec.Missing) != 0 {
		t.Fatalf("%+v", rec)
	}
	if state(j, KindPublication, 0) != ObjCreated {
		t.Error("not marked")
	}
	n := len(*log)
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, l := range (*log)[n:] {
		if strings.Contains(l, "CREATE PUBLICATION") && strings.HasPrefix(l, "src g0:") {
			t.Error("the adopted publication was made again")
		}
	}
}

func TestRecoverLeavesWhatDoesNotExistPlanned(t *testing.T) {
	r, j, s, _, _ := newRun()
	s.failOn = "CREATE ROLE"
	_ = r.Prepare(context.Background())
	s.failOn = ""
	// the failing statement was logged, so the fake says the role exists; take it away to model a crash before the statement
	s.gone = map[string]bool{"0/role/kingres_xfer_7": true}
	rec, err := r.Recover(context.Background())
	if err != nil || len(rec.Adopted) != 0 {
		t.Fatalf("%+v %v", rec, err)
	}
	if state(j, KindRole, 0) != ObjPlanned {
		t.Error("an object that is not there was marked")
	}
}

func TestRecoverReportsACreatedObjectThatIsGone(t *testing.T) {
	r, j, s, _, _ := newRun()
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.gone = map[string]bool{"1/slot/kingres_xfer_7_g1": true}
	rec, err := r.Recover(context.Background())
	if err != nil || len(rec.Missing) != 1 || rec.Missing[0] != "group 1: slot kingres_xfer_7_g1" {
		t.Fatalf("%+v %v", rec, err)
	}
	// it is not made again silently: the slot held the position of the stream
	if state(j, KindSlot, 1) != ObjCreated {
		t.Error("the record was changed")
	}
}

func TestRecoverReadsTheOIDOfASubscriptionThatWasMadeBeforeTheCrash(t *testing.T) {
	r, j, _, tg, _ := newRun()
	// the target fails after logging the statement: the subscription exists, its OID was never recorded
	fail := &failingTarget{fakeTarget: tg, on: "CREATE SUBSCRIPTION"}
	r.Target = fail
	if err := r.Prepare(context.Background()); err == nil {
		t.Fatal("no failure")
	}
	r.Target = tg
	rec, err := r.Recover(context.Background())
	if err != nil || len(rec.Adopted) == 0 {
		t.Fatalf("%+v %v", rec, err)
	}
	found := false
	for _, o := range j.objs {
		if o.Kind == KindSubscription && o.State == ObjCreated && o.OID == 16400 {
			found = true
		}
	}
	if !found {
		t.Errorf("%+v", j.objs)
	}
}

type failingTarget struct {
	*fakeTarget
	on string
}

func (f *failingTarget) Exec(ctx context.Context, st Stmt) error {
	err := f.fakeTarget.Exec(ctx, st)
	if err == nil && strings.Contains(st.SQL, f.on) {
		return errors.New("crash")
	}
	return err
}

func TestRecoverRefusesATableThatIsNotOurs(t *testing.T) {
	r, j, _, tg, _ := newRun()
	fail := &failingTarget{fakeTarget: tg, on: "CREATE TABLE orders"}
	r.Target = fail
	if err := r.Prepare(context.Background()); err == nil {
		t.Fatal("no failure")
	}
	r.Target = tg
	tg.marker = "kingres-transfer:other-cluster:7:a1b2c3d4"
	rec, err := r.Recover(context.Background())
	if !errors.Is(err, ErrNotOurs) || len(rec.Foreign) != 1 {
		t.Fatalf("%+v %v", rec, err)
	}
	for _, o := range j.objs {
		if o.Kind == KindTable && o.State == ObjCreated {
			t.Errorf("%s was marked as ours", o.Name)
		}
	}
	// the same table with this transfer's marker is adopted
	tg.marker = "kingres-transfer:c-9f3.example:7:a1b2c3d4"
	if rec, err = r.Recover(context.Background()); err != nil || len(rec.Adopted) != 1 {
		t.Fatalf("%+v %v", rec, err)
	}
}

// ExecSecret goes through the failing Exec, so that a crash after the statement with the password is modelled too.
func (f *failingTarget) ExecSecret(ctx context.Context, session []Stmt, st Stmt) error {
	for _, s := range session {
		if err := f.Exec(ctx, s); err != nil {
			return err
		}
	}
	return f.Exec(ctx, st)
}
