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

// Review of 0.5.0, L5: an instance that restartOrder did not list is added with its StoreHost (the primary of the map group extends the lease of the task) and keeps the rule
// that a standby comes before the primary of its group.
func TestAppendMissingPendingKeepsStoreHostAndTheStandbyFirstOrder(t *testing.T) {
	pairs := []standbyPair{{Group: 0, Server: "s2", InstanceID: 101, PrimaryServer: "s1"}}
	sn := snap(pairs, map[string]map[string]string{}, "s1", "s2")
	sn.primaries = map[int32]string{0: "s1"}
	for _, s := range []string{"s1", "s2"} {
		for i := range sn.states[s].Instances {
			sn.states[s].Instances[i].Pending = []string{"archive_mode"}
		}
	}
	all := map[string]bool{"s1": true, "s2": true}
	// the order holds the primary of group 0 first, and lacks the standby and the other instances
	got := appendMissingPending(sn, all, []restartEntry{{Server: "s1", Instance: 1, Role: "primary", StoreHost: true}})
	pi, si := -1, -1
	for i, e := range got {
		if e.Server == "s1" && e.Instance == 1 {
			pi = i
			if !e.StoreHost {
				t.Error("the order's own entry lost its StoreHost")
			}
		}
		if e.Server == "s2" && e.Instance == 101 {
			si = i
			if e.StoreHost {
				t.Error("a standby does not hold the store")
			}
		}
	}
	if pi < 0 || si < 0 || si > pi {
		t.Fatalf("the standby of group 0 must come before its primary: %+v", got)
	}
	// the primary of the map group, when the order lacks it, is added with StoreHost
	got = appendMissingPending(sn, all, nil)
	for _, e := range got {
		if e.Server == "s1" && e.Instance == 1 && !e.StoreHost {
			t.Errorf("an added primary of the map group has no StoreHost: %+v", got)
		}
		if e.StoreHost && !(e.Server == "s1" && e.Instance == 1) {
			t.Errorf("StoreHost on %+v", e)
		}
	}
	if si, pi = index2(got, "s2", 101), index2(got, "s1", 1); si < 0 || pi < 0 || si > pi {
		t.Errorf("added standby after its primary: %+v", got)
	}
}

func index2(o []restartEntry, server string, inst int) int {
	for i, e := range o {
		if e.Server == server && e.Instance == inst {
			return i
		}
	}
	return -1
}

// Three servers, each with the primary of its own group as instance 1 (group 0, 1, 2 on s1, s2, s3) and the standbys of the other two groups: the restart goes one
// group at a time with the standbys of a group before its primary. Instance 1 of s2 and s3 used to count as group 0, so their primaries came before the
// standbys of their groups.
func TestRestartOrderKnowsTheGroupOfInstanceOneOnEveryServer(t *testing.T) {
	pairs := []standbyPair{
		{Group: 0, Server: "s2", InstanceID: 100, PrimaryServer: "s1"},
		{Group: 1, Server: "s1", InstanceID: 101, PrimaryServer: "s2"},
		{Group: 2, Server: "s1", InstanceID: 102, PrimaryServer: "s3"},
	}
	sn := snap(pairs, map[string]map[string]string{}, "s1", "s2", "s3")
	sn.primaries = map[int32]string{0: "s1", 1: "s2", 2: "s3"}
	all := map[string]bool{"s1": true, "s2": true, "s3": true}
	order, conflict := restartOrder(sn, all, nil)
	if conflict != "" {
		t.Fatal(conflict)
	}
	for _, c := range []struct {
		standby, primary string
		si, pi           int
	}{{"s2", "s1", 100, 1}, {"s1", "s2", 101, 1}, {"s1", "s3", 102, 1}} {
		if index(order, c.standby, c.si) > index(order, c.primary, c.pi) {
			t.Errorf("the standby %s:%d must come before its primary %s:%d: %+v", c.standby, c.si, c.primary, c.pi, order)
		}
	}
}
