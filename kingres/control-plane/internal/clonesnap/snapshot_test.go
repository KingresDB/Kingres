// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clonesnap

import (
	"strings"
	"testing"
)

// The count limit: a database that holds the most takes no more; failed snapshots are not counted by the caller.
func TestCheckSnapshotCount(t *testing.T) {
	for _, c := range []struct {
		held, max int
		refused   bool
	}{{0, 5, false}, {4, 5, false}, {5, 5, true}, {6, 5, true}, {0, 1, false}, {1, 1, true}} {
		got := CheckSnapshotCount(c.held, c.max)
		if (got != nil) != c.refused {
			t.Errorf("held %d max %d: %v", c.held, c.max, got)
		}
		if got != nil && (got.Code != CodeSnapshotLimit || !strings.Contains(got.Detail, "maxPerDatabase")) {
			t.Errorf("the refusal: %+v", got)
		}
	}
}

func shareInstance(group, id int32, total, db int64) PlanInstance {
	return PlanInstance{InstanceID: id, GroupID: group, DatabaseBytes: db, DataDirTotalBytes: total}
}

// The share limit: what the snapshots of the group hold plus the new one, against the file system of each instance (standbys too); the worst instance is named; an
// instance whose file system size is not known is not checked.
func TestCheckSnapshotShare(t *testing.T) {
	plan := Plan{Servers: []PlanServer{
		{ServerID: "a", Instances: []PlanInstance{shareInstance(1, 11, 1000*MiB, 100*MiB), shareInstance(2, 12, 1000*MiB, 100*MiB)}},
		{ServerID: "b", Instances: []PlanInstance{shareInstance(1, 21, 500*MiB, 100*MiB)}},
	}}
	// 30 percent of 1000 MiB is 300 MiB, of 500 MiB 150 MiB.
	if n := CheckSnapshotShare(plan, map[int32]int64{1: 50 * MiB, 2: 0}, 30); n != nil {
		t.Errorf("150 MiB of 300 and of 150: %+v", n)
	}
	n := CheckSnapshotShare(plan, map[int32]int64{1: 51 * MiB}, 30)
	if n == nil || n.ServerID != "b" || n.InstanceID != 21 || n.Code != CodeSnapshotLimit {
		t.Errorf("151 MiB of 150 on server b: %+v", n)
	}
	n = CheckSnapshotShare(plan, map[int32]int64{1: 300 * MiB, 2: 150 * MiB}, 30)
	if n == nil || n.ServerID != "b" {
		t.Errorf("the instance that is over by the most is named: %+v", n)
	}
	if n := CheckSnapshotShare(Plan{Servers: []PlanServer{{ServerID: "a", Instances: []PlanInstance{shareInstance(1, 11, 0, 1<<40)}}}}, nil, 30); n != nil {
		t.Errorf("an unknown file system size: %+v", n)
	}
	// A larger share lets it through.
	if n := CheckSnapshotShare(plan, map[int32]int64{1: 51 * MiB}, 40); n != nil {
		t.Errorf("40 percent: %+v", n)
	}
}

func TestSnapshotSpaceHigh(t *testing.T) {
	for _, c := range []struct {
		total, held int64
		percent     int
		want        bool
	}{{1000 * MiB, 239 * MiB, 30, false}, {1000 * MiB, 240 * MiB, 30, true}, {1000 * MiB, 300 * MiB, 30, true}, {0, 1, 30, false}, {1000 * MiB, 1, 0, false}} {
		if got := SnapshotSpaceHigh(c.total, c.held, c.percent); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// Going back is refused for a snapshot that is not ready and for one taken on another topology; the map version does not count (C-k); a snapshot with no recorded
// topology (a failed one) gives only the state as the reason.
func TestSnapshotCanGoBack(t *testing.T) {
	fp := Fingerprint{Term: 3, MapVersion: 7, Servers: []string{"a"},
		Nodes:     []FPNode{{Group: 1, Host: "a", Port: 5432, Role: "primary", Active: true}},
		Primaries: []FPPrimary{{Group: 1, Server: "a", Instance: 1}}}
	if ok, why := SnapshotCanGoBack(SnapshotReady, fp.Stored(), fp); !ok || len(why) != 0 {
		t.Errorf("the same topology: %v %v", ok, why)
	}
	later := fp
	later.MapVersion = 99
	if ok, why := SnapshotCanGoBack(SnapshotReady, fp.Stored(), later); !ok {
		t.Errorf("the map version must not count: %v %v", ok, why)
	}
	failover := fp
	failover.Term = 4
	failover.Nodes = []FPNode{{Group: 1, Host: "a", Port: 5433, Role: "primary", Active: true}}
	if ok, why := SnapshotCanGoBack(SnapshotReady, fp.Stored(), failover); ok || len(why) != 1 || why[0] != "topology_changed" {
		t.Errorf("a failover since: %v %v", ok, why)
	}
	if ok, why := SnapshotCanGoBack(SnapshotCreating, fp.Stored(), fp); ok || len(why) != 1 || why[0] != "snapshot_not_ready" {
		t.Errorf("a snapshot that is being made: %v %v", ok, why)
	}
	if ok, why := SnapshotCanGoBack(SnapshotFailed, Fingerprint{}, fp); ok || len(why) != 1 || why[0] != "snapshot_not_ready" {
		t.Errorf("a failed snapshot has no topology to compare: %v %v", ok, why)
	}
	if ok, why := SnapshotCanGoBack(SnapshotIncomplete, fp.Stored(), failover); ok || len(why) != 2 || why[0] != "snapshot_not_ready" || why[1] != "topology_changed" {
		t.Errorf("both reasons, sorted: %v %v", ok, why)
	}
}
