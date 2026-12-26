// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"slices"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// What counts as a claim on the primary of a group when a held old primary is confirmed (issue 120).
func TestClaimedGroups(t *testing.T) {
	got := claimedGroups("a",
		[]instance.Role{{Group: 1, Role: instance.RolePrimary}, {Group: 2, Role: instance.RoleStandby}},
		[]ha.LeaseInfo{{Group: 3, Holder: "a", State: lease.StateHeld}, {Group: 4, Holder: "a", State: lease.StateLost},
			{Group: 5, Holder: "b", State: lease.StateHeld}, {Group: 1, Holder: "a", State: lease.StateHeld}},
		[]int32{6})
	if want := []int32{1, 3, 4, 6}; !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	if got := claimedGroups("a", nil, nil, nil); got == nil {
		t.Fatal("no claim must be an empty list, not null: a missing list holds the asking server back")
	}
}
