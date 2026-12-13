// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import "testing"

// Issue 73: after a switchover the promoted standby (instance 102 of server s1, group 2) has no standby record any more and is not instance 1. It is in the
// restart order and in the task input, and the standbys of its group come before it.
func TestRestartOrderKeepsAPromotedStandby(t *testing.T) {
	pairs := []standbyPair{{Group: 2, Server: "s2", InstanceID: 102, PrimaryServer: "s1"}} // the old primary of group 2 became the standby on s2
	sn := snap(pairs, map[string]map[string]string{}, "s1", "s2")
	sn.primaries = map[int32]string{2: "s1"}
	sn.states["s1"].Instances = append(sn.states["s1"].Instances, InstanceInfo{ID: 102, Role: "primary", Pending: []string{"archive_mode"}})
	sn.states["s1"].Instances[0].Pending = []string{"archive_mode"}
	sn.states["s2"].Instances[0].Pending = []string{"archive_mode"}
	sn.states["s2"].Instances[1].Pending = []string{"archive_mode"}
	all := map[string]bool{"s1": true, "s2": true}
	order, conflict := restartOrder(sn, all, nil)
	if conflict != "" {
		t.Fatal(conflict)
	}
	if len(order) != 4 {
		t.Fatalf("want all 4 instances: %+v", order)
	}
	pi := index(order, "s1", 102)
	if pi < 0 || order[pi].Role != "primary" || order[pi].Group != 2 {
		t.Fatalf("the promoted instance: %+v", order)
	}
	if index(order, "s2", 102) > pi {
		t.Errorf("the standby of group 2 must come before its primary: %+v", order)
	}
	// the task input lists every pending instance, and an instance that the order lacks is added last
	missing := []restartEntry{{Server: "s2", Instance: 1}}
	got := appendMissingPending(sn, all, missing)
	if len(got) != 4 || got[1].Server != "s1" {
		t.Errorf("%+v", got)
	}
	if n := len(appendMissingPending(sn, all, got)); n != 4 {
		t.Errorf("an instance was added twice: %d", n)
	}
}
