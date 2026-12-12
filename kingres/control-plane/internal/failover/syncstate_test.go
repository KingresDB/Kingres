// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import "testing"

func TestSyncStateOfAStandbyAsItsPrimaryListsIt(t *testing.T) {
	for _, c := range []struct {
		listed    []int64
		ok        bool
		streaming bool
		want      string
	}{
		{[]int64{1, 2}, true, true, "quorum"},
		{[]int64{2}, true, true, "async"},
		{[]int64{1}, true, false, ""},
		{nil, false, true, ""},
	} {
		if got := syncStateOf(c.listed, c.ok, 1, c.streaming); got != c.want {
			t.Errorf("%+v: %q, want %q", c, got, c.want)
		}
	}
}
