// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreplan

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A restore of a cluster to a point at which a primary ran on another server is refused by the plan; records that settle nothing give a note instead.
func TestAClusterRestoreRefusesAPointWhereAPrimaryRanElsewhere(t *testing.T) {
	f := newFixture(t)
	f.wal(t, 1, 1, 12)
	p := int64(7)
	in := f.inputs(Request{Kind: KindCluster, Target: Target{Type: TargetRestorePoint, RestorePointID: &p}}, backup("full-b", "", 1, 5, 6, now.Add(-5*time.Hour)))
	in.Point = point("rp-1", 8, 1, true)
	in.LiveGroups = []int{0}
	in.Moved, in.Members = []MovedPrimary{{Group: 0, Then: "s1", Now: "s3"}}, []string{"s1", "s3"}
	_, err := Build(context.Background(), in)
	if code(err) != CodeTopologyChanged || !strings.Contains(err.Error(), "shard group 0 ran on s1 and runs on s3") || !strings.Contains(err.Error(), "kingres-cli server failover s3") {
		t.Fatalf("a moved primary: %v", err)
	}
	in.Moved, in.Uncertain = nil, []int{0}
	plan, err := Build(context.Background(), in)
	if err != nil || len(plan.Notes) == 0 || !strings.Contains(strings.Join(plan.Notes, " "), "not known for certain") {
		t.Fatalf("an unsettled record: %v %v", err, plan.Notes)
	}
}
