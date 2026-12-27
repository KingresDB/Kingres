// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

type epochFake struct {
	records []lease.GroupRecord
	fail    map[string]bool // Records fails for a member set that names one of these
	asked   [][]string
	learned []string
	err     error // of Learn on this server
}

func (f *epochFake) Records(_ context.Context, members []string) ([]lease.GroupRecord, error) {
	f.asked = append(f.asked, members)
	for _, s := range members {
		if f.fail[s] {
			return nil, errors.New("no majority")
		}
	}
	return f.records, nil
}
func (f *epochFake) Learn(_ []lease.GroupRecord, members []string) error {
	f.learned = members
	return f.err
}
func (f *epochFake) Forget() error  { return nil }
func (f *epochFake) Told() []string { return f.learned }

func TestMemberSets(t *testing.T) {
	rows := []serverRow{{ID: "b", Status: StatusActive}, {ID: "a", Status: StatusActive}, {ID: "n", Status: "pending"}, {ID: "p", Status: "pending"}}
	from, to := memberSets(rows, "n", "")
	if !slices.Equal(from, []string{"a", "b"}) || !slices.Equal(to, []string{"a", "b", "n"}) {
		t.Fatalf("add: %v %v", from, to)
	}
	from, to = memberSets(rows, "", "b")
	if !slices.Equal(from, []string{"a", "b"}) || !slices.Equal(to, []string{"a"}) {
		t.Fatalf("remove: %v %v", from, to)
	}
}

// A dead server removed from a cluster of two: the old set has no majority, the records of the one that stays are taken.
func TestHandEpochsRemovingADeadServer(t *testing.T) {
	f := &epochFake{records: []lease.GroupRecord{{Group: 0, Epoch: 2, Owner: "a"}}, fail: map[string]bool{"b": true}}
	m := &Manager{Self: "a", Epochs: f}
	if err := m.handEpochs(context.Background(), []string{"a", "b"}, []string{"a"}, ""); err != nil {
		t.Fatal(err)
	}
	if len(f.asked) != 2 || !slices.Equal(f.learned, []string{"a"}) {
		t.Fatalf("asked %v, learned %v", f.asked, f.learned)
	}
	// A server is never added on the word of the new set.
	err := m.handEpochs(context.Background(), []string{"a", "b"}, []string{"a", "b", "c"}, "c")
	if err == nil || !strings.Contains(err.Error(), "reading the epochs") {
		t.Fatalf("%v", err)
	}
	f.fail, f.err = nil, errors.New("disk full")
	if err := m.handEpochs(context.Background(), []string{"a"}, []string{"a"}, ""); err == nil {
		t.Fatal("a change went on although the records were not written")
	}
}

// An add that failed after the members were told leaves no server behind that the lease would still count.
func TestForgetFailedAdd(t *testing.T) {
	f := &epochFake{learned: []string{"a", "n"}}
	m := &Manager{Self: "a", Epochs: f}
	m.forgetFailedAdd("x")
	if !slices.Equal(f.learned, []string{"a", "n"}) {
		t.Fatalf("a server that was never told: %v", f.learned)
	}
	m.forgetFailedAdd("n")
	if !slices.Equal(f.learned, []string{"a"}) {
		t.Fatalf("%v", f.learned)
	}
}

// An add, a removal and a list left behind by a failed add, each as the member task calls it.
func TestChangeEpochs(t *testing.T) {
	rows := []serverRow{{ID: "a", Status: StatusActive}, {ID: "b", Status: StatusActive}, {ID: "n", Status: StatusPending}}
	f := &epochFake{}
	m := &Manager{Self: "a", Epochs: f, serverRows: func(context.Context) ([]serverRow, error) { return rows, nil }}
	if err := m.changeEpochs(context.Background(), "", "b"); err != nil || !slices.Equal(f.learned, []string{"a"}) {
		t.Fatalf("removal: %v %v", err, f.learned)
	}
	f.learned = []string{"a", "n"}
	if err := m.ReconcileEpochMembers(context.Background()); err != nil || !slices.Equal(f.learned, []string{"a", "n"}) {
		t.Fatalf("while an add is under way: %v %v", err, f.learned)
	}
	rows = rows[:1]
	if err := m.ReconcileEpochMembers(context.Background()); err != nil || !slices.Equal(f.learned, []string{"a"}) {
		t.Fatalf("after it failed: %v %v", err, f.learned)
	}
}

// A server is not added when the old members' records cannot be read, even if the new set would answer; and a member list of a real
// cluster is never shrunk or completed by the reconciliation.
func TestEpochMembersEdges(t *testing.T) {
	f := &epochFake{fail: map[string]bool{"a": true}}
	m := &Manager{Self: "b", Epochs: f}
	if err := m.handEpochs(context.Background(), []string{"a", "b"}, []string{"b", "c"}, "c"); err == nil || f.learned != nil {
		t.Fatalf("added on the word of the new set: %v %v", err, f.learned)
	}
	rows := []serverRow{{ID: "a", Status: StatusActive}, {ID: "b", Status: StatusActive}}
	f = &epochFake{learned: []string{"a", "b", "n"}}
	m = &Manager{Self: "a", Epochs: f, serverRows: func(context.Context) ([]serverRow, error) { return rows, nil }}
	if err := m.ReconcileEpochMembers(context.Background()); err != nil || len(f.learned) != 3 {
		t.Fatalf("%v %v", err, f.learned)
	}
}

// While the first add of a cluster of one is under way the list it was told stays.
func TestReconcileLeavesAnAddAlone(t *testing.T) {
	rows := []serverRow{{ID: "a", Status: StatusActive}, {ID: "n", Status: StatusPending}}
	f := &epochFake{learned: []string{"a", "n"}}
	m := &Manager{Self: "a", Epochs: f, serverRows: func(context.Context) ([]serverRow, error) { return rows, nil }}
	if err := m.ReconcileEpochMembers(context.Background()); err != nil || len(f.learned) != 2 {
		t.Fatalf("%v %v", err, f.learned)
	}
}
