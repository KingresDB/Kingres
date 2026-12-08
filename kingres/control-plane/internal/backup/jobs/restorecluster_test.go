// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
)

// The map group is promoted last: the other groups are promoted while it is still paused, so that nothing of the catalogue acts before every group is up (design 13.2 step 9).
func TestTheMapGroupIsPromotedLast(t *testing.T) {
	var in []restoreplan.GroupPlan
	for _, g := range []int{0, 1, 2, 3} {
		in = append(in, restoreplan.GroupPlan{GroupID: g})
	}
	out := promotionOrder(in)
	if len(out) != 4 || out[3].GroupID != 0 || out[0].GroupID != 1 || out[1].GroupID != 2 || out[2].GroupID != 3 {
		t.Fatalf("%+v", out)
	}
	if got := promotionOrder(in[1:]); len(got) != 3 || got[0].GroupID != 1 {
		t.Fatalf("a restore without the map group keeps the order: %+v", got)
	}
}
