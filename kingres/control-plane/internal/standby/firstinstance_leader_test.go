// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import "testing"

// A smaller replica count removes no standby that is in the first instance of a server that stays; a server that left
// the cluster has its record removed.
func TestTheLeaderKeepsAStandbyInTheFirstInstance(t *testing.T) {
	top := topology{ring: []Server{{ID: "a"}, {ID: "b"}, {ID: "c"}}, groups: []groupInfo{{ID: 0, Primary: "a", Port: 5432}}}
	rec := func(id int64, server string, dir int) Record {
		return Record{ID: id, Group: 0, Server: server, PrimaryServer: "a", InstanceID: dir, State: stateReady}
	}
	l := &Leader{}
	for name, c := range map[string]struct {
		rec  Record
		want int
	}{"first instance": {rec(1, "b", 1), 0}, "standby directory": {rec(1, "b", 100), 1}, "server gone": {rec(1, "gone", 1), 1}} {
		if got := len(l.diff(top, []Record{c.rec}, 0).Remove); got != c.want {
			t.Errorf("%s: %d removals, want %d", name, got, c.want)
		}
	}
}
