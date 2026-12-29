// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package gather

import (
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The rows of the alert table are replicated: after a failover of the map group two servers list the same ones, each with
// an id of its own. Every alert is shown once, also page by page, with the id that can be acknowledged.
func TestMergeAlertsShowsAReplicatedAlertOnce(t *testing.T) {
	at := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	alert := func(ordinal int, local int64, kind, state string) api.Alert {
		return api.Alert{ID: AlertID(ordinal, local), Kind: kind, State: state, RaisedAt: at}
	}
	// Server 1 reads a copy of the table of server 2; all three rows were raised in one pass, so they share the time.
	copyList := []api.Alert{alert(1, 3, "c", "open"), alert(1, 2, "b", "resolved"), alert(1, 1, "a", "open")}
	primary := []api.Alert{alert(2, 3, "c", "open"), alert(2, 2, "b", "open"), alert(2, 1, "a", "open")}
	want := map[string]int64{"c": AlertID(2, 3), "b": AlertID(1, 2), "a": AlertID(2, 1)}
	for _, limit := range []int{1, 2, 10} {
		got := map[string][]int64{}
		var after *AlertKey
		for pages := 0; ; pages++ {
			if pages > 6 {
				t.Fatalf("limit %d: paging does not end", limit)
			}
			page := func(l []api.Alert) []api.Alert {
				var out []api.Alert
				for _, a := range l {
					if (after == nil || after.Before(AlertKey{a.RaisedAt, a.ID})) && len(out) <= limit {
						out = append(out, a)
					}
				}
				return out
			}
			items, next := MergeAlerts([][]api.Alert{page(copyList), page(primary)}, after, limit, true, false)
			for _, a := range items {
				got[a.Kind] = append(got[a.Kind], a.ID)
			}
			if next == nil {
				break
			}
			after = next
		}
		for kind, id := range want {
			// Where a page ends between the alerts of one time, the id of the copy may be the one shown.
			if len(got[kind]) != 1 || limit == 10 && got[kind][0] != id {
				t.Errorf("limit %d: alert %s is shown with %v, want %d once", limit, kind, got[kind], id)
			}
		}
	}
}
