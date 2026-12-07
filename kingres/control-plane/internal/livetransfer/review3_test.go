// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"testing"
)

// F1 of the third review: a transfer that was never rotated has only the base role. After its teardown nothing of the source may stay created or planned, or the keeper
// opens the ended transfer at every pass for ever.
func TestTeardownOfABaseRoleOnlyLeavesNothingCreated(t *testing.T) {
	r, j, _, tg, _ := preparedRun(t)
	tg.marker = mustMarker(t, r)
	rem, err := r.Teardown(context.Background(), TeardownOptions{})
	if err != nil || !rem.Empty() {
		t.Fatalf("%v %+v", err, rem)
	}
	for _, o := range j.objs {
		if o.Side == SideSource && o.State != ObjDropped {
			t.Errorf("%s stays %s after a complete teardown", o.key(), o.State)
		}
	}
}
