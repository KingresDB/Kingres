// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
)

type fakeLeases struct{ infos []ha.LeaseInfo }

func (f fakeLeases) Holds(int32) bool     { return false }
func (f fakeLeases) Info() []ha.LeaseInfo { return f.infos }

// Issue 81: the enforcement of a group is what the server that runs its primary knows, whichever server answers.
func TestLeaseViewsEnforcementIsThePrimarysServers(t *testing.T) {
	cat := deadServerCatalog() // group 0 primary on a, group 1 on b, group 2 on c
	// Server a answers: it runs group 0 (enforced), and granted the leases of groups 1 and 2 (a grant record knows nothing of enforcement).
	reg := ha.NewRegistry()
	reg.SetLeases(fakeLeases{infos: []ha.LeaseInfo{
		{Group: 0, Holder: "a", State: "held", Enforced: true},
		{Group: 1, Holder: "b", State: "granted"},
		{Group: 2, Holder: "c", State: "granted"},
	}})
	asked := map[string]int{}
	reg.SetPeerLeases("a", func(_ context.Context, server string) ([]ha.LeaseInfo, error) {
		asked[server]++
		switch server {
		case "b":
			return []ha.LeaseInfo{{Group: 1, Holder: "b", State: "held", Enforced: true}}, nil
		case "c":
			return []ha.LeaseInfo{{Group: 2, Holder: "c", State: "held", Enforced: false}}, nil
		}
		return nil, errors.New("unreachable")
	})
	s := &Store{}
	s.opts.HA = reg
	got := s.leaseViews(context.Background(), cat, []int32{0, 1, 2}, nil)
	want := map[int32]struct {
		enf bool
		by  string
	}{0: {true, "a"}, 1: {true, "b"}, 2: {false, "c"}}
	for g, w := range want {
		l := got[g]
		if l == nil || l.EnforcedBy == nil || l.Enforced != w.enf || *l.EnforcedBy != w.by {
			t.Errorf("group %d: %+v, want enforced=%v by %s", g, l, w.enf, w.by)
		}
	}
	if got[1].State != "granted" || got[0].State != "held" {
		t.Errorf("the state stays what the answering server knows: %+v %+v", got[0], got[1])
	}
	if asked["a"] != 0 || asked["b"] != 1 || asked["c"] != 1 {
		t.Errorf("each other server is asked once: %v", asked)
	}
}

func TestLeaseViewsUnknownWhenThePrimarysServerCannotBeAsked(t *testing.T) {
	cat := deadServerCatalog()
	reg := ha.NewRegistry()
	reg.SetLeases(fakeLeases{infos: []ha.LeaseInfo{{Group: 1, Holder: "b", State: "granted", Enforced: true}, {Group: 2, Holder: "c", State: "granted"}}})
	reg.SetPeerLeases("a", func(_ context.Context, server string) ([]ha.LeaseInfo, error) { return nil, errors.New("unreachable") })
	s := &Store{}
	s.opts.HA = reg
	// b fails to answer, c is silent (dead or suspect): both are unknown, never "not enforced" by a name.
	got := s.leaseViews(context.Background(), cat, []int32{1, 2}, map[string]bool{"c": true})
	for _, g := range []int32{1, 2} {
		if l := got[g]; l == nil || l.EnforcedBy != nil || l.Enforced {
			t.Errorf("group %d: %+v, want unknown (enforcedBy null, enforced false)", g, l)
		}
	}
}

func TestEnforcementOfIgnoresAGrantRecord(t *testing.T) {
	infos := []ha.LeaseInfo{{Group: 1, Holder: "b", State: "granted", Enforced: true}}
	if _, known := enforcementOf(infos, 1, "b"); known {
		t.Error("a grant record is not the primary's own record")
	}
	infos = append(infos, ha.LeaseInfo{Group: 2, Holder: "b", State: "none", Enforced: true})
	if li, known := enforcementOf(infos, 2, "b"); !known || !li.Enforced {
		t.Errorf("own record: enforced=%v known=%v", li.Enforced, known)
	}
}

// Whether a returning old primary is refused is what the server that runs the primary says.
func TestLeaseViewsShowTheProtection(t *testing.T) {
	cat := deadServerCatalog()
	reg := ha.NewRegistry()
	reg.SetLeases(fakeLeases{infos: []ha.LeaseInfo{{Group: 1, Holder: "b", State: "granted"}}})
	reg.SetPeerLeases("a", func(context.Context, string) ([]ha.LeaseInfo, error) {
		return []ha.LeaseInfo{{Group: 1, Holder: "b", State: "held", ProtectionWaitsFor: []string{"c"}}}, nil
	})
	s := &Store{}
	s.opts.HA = reg
	l := s.leaseViews(context.Background(), cat, []int32{1}, nil)[1]
	if l == nil || l.OldPrimaryRefused == nil || *l.OldPrimaryRefused || len(l.OldPrimaryWaitsFor) != 1 {
		t.Fatalf("%+v", l)
	}
}
