// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

type fakeRuleStore struct{ rules map[int64]InRulePlan }

func (s *fakeRuleStore) set() instance.TransferRules {
	out := instance.TransferRules{Revision: 1}
	for _, p := range s.rules {
		out.Rules = append(out.Rules, p.Rule)
	}
	return out
}
func (s *fakeRuleStore) Put(_ context.Context, p InRulePlan) (instance.TransferRules, error) {
	if s.rules == nil {
		s.rules = map[int64]InRulePlan{}
	}
	s.rules[p.TransferID] = p
	return s.set(), nil
}
func (s *fakeRuleStore) Delete(_ context.Context, id int64) (instance.TransferRules, error) {
	delete(s.rules, id)
	return s.set(), nil
}

type fakeApplier struct {
	sets []instance.TransferRules
	fail error
}

func (a *fakeApplier) ApplyTransferRules(_ context.Context, s instance.TransferRules) error {
	if a.fail != nil {
		return a.fail
	}
	a.sets = append(a.sets, s)
	return nil
}

func TestPlanInRules(t *testing.T) {
	p, err := PlanInRules(7, "alice", "kingres_transfer_7_ab12cd34")
	if err != nil || !p.Rule.Reject || p.Object().Name != "kingres_transfer_7_ab12cd34/alice" || p.Object().Kind != KindAccessRule {
		t.Fatalf("%+v %v", p, err)
	}
	for _, c := range []struct {
		id       int64
		role, db string
	}{{0, "alice", "d"}, {7, "all", "d"}, {7, "kingresd", "d"}, {7, "kingres_xfer_3", "d"}, {7, "+g", "d"}, {7, "a,b", "d"}, {7, "alice", "all"}, {7, "alice", `a"b`}, {7, "", "d"}} {
		if _, err := PlanInRules(c.id, c.role, c.db); !errors.Is(err, ErrPlan) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestApplyAndRemoveInRules(t *testing.T) {
	var log []string
	j := &fakeJournal{log: &log}
	st, ap := &fakeRuleStore{}, &fakeApplier{}
	p, _ := PlanInRules(7, "alice", "kingres_transfer_7_ab12cd34")
	ctx := context.Background()
	// A failed apply leaves the record planned and the rule stored; the same call again finishes it.
	ap.fail = errors.New("server 2 unreachable")
	if err := ApplyInRules(ctx, j, st, ap, p); err == nil {
		t.Fatal("a failed apply was reported as done")
	}
	if len(j.objs) != 1 || j.objs[0].State != ObjPlanned {
		t.Fatalf("%+v", j.objs)
	}
	ap.fail = nil
	if err := ApplyInRules(ctx, j, st, ap, p); err != nil || j.objs[0].State != ObjCreated || len(ap.sets) != 1 || len(ap.sets[0].Rules) != 1 {
		t.Fatalf("%+v %+v %v", j.objs, ap.sets, err)
	}
	// Done already: nothing is applied again.
	if err := ApplyInRules(ctx, j, st, ap, p); err != nil || len(ap.sets) != 1 {
		t.Fatalf("applied twice: %v %d", err, len(ap.sets))
	}
	// The removal applies the empty set, closes the record, and can be repeated or made for a transfer that never had a rule.
	if err := RemoveInRules(ctx, j, st, ap, 7); err != nil || j.objs[0].State != ObjDropped || len(ap.sets) != 2 || len(ap.sets[1].Rules) != 0 {
		t.Fatalf("%+v %+v %v", j.objs, ap.sets, err)
	}
	if err := RemoveInRules(ctx, j, st, ap, 7); err != nil {
		t.Fatal(err)
	}
	if err := RemoveInRules(ctx, &fakeJournal{log: &log}, st, ap, 99); err != nil {
		t.Fatal(err)
	}
	// A removal that cannot reach a server does not close the record.
	_, _ = PlanInRules(8, "bob", "d8")
	p8, _ := PlanInRules(8, "bob", "kingres_transfer_8_aa")
	_ = ApplyInRules(ctx, j, st, ap, p8)
	ap.fail = errors.New("down")
	if err := RemoveInRules(ctx, j, st, ap, 8); err == nil || j.objs[len(j.objs)-1].State == ObjDropped {
		t.Errorf("closed although a server still has the rule: %v %+v", err, j.objs)
	}
}
