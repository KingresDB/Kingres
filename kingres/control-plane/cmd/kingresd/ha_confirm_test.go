// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"slices"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// What counts as a claim on the primary of a group when a held old primary is confirmed (issue 120).
func TestClaimedGroups(t *testing.T) {
	got := claimedGroups("a",
		[]instance.Role{{Group: 1, Role: instance.RolePrimary, Term: 4}, {Group: 2, Role: instance.RoleStandby}},
		[]ha.LeaseInfo{{Group: 3, Holder: "a", State: lease.StateHeld}, {Group: 4, Holder: "a", State: lease.StateLost},
			{Group: 5, Holder: "b", State: lease.StateHeld}, {Group: 1, Holder: "a", State: lease.StateHeld}},
		[]int32{6})
	want := []lease.Claim{{Group: 1, Term: 4}, {Group: 3, Term: lease.TermUnknown}, {Group: 4, Term: lease.TermUnknown}, {Group: 6, Term: lease.TermUnknown}}
	if !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	if got := claimedGroups("a", nil, nil, nil); got == nil {
		t.Fatal("no claim must be an empty list, not null: a missing list means an older version")
	}
}

// An abandoned promotion leaves a role file primary over a standby: it claims nothing (review M2 of issue 120).
func TestARoleFileOfAGivenUpPromotionClaimsNothing(t *testing.T) {
	primary := instance.Role{Group: 1, Role: instance.RolePrimary}
	local := []cluster.LocalInstance{{ID: 100, Role: primary}, {ID: 101, Role: instance.Role{Group: 2, Role: instance.RolePrimary}},
		{ID: 102, Role: instance.Role{Group: 3, Role: instance.RolePrimary}, Unfinished: true}}
	got := primaryRoles(local, func(id int) bool { return id == 101 })
	if !slices.Equal(got, []instance.Role{primary}) {
		t.Fatalf("%v", got)
	}
}
