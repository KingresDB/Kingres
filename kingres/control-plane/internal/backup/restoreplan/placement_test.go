// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreplan

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPlacement(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 1, 10, m, 0, 0, time.UTC) }
	mv := func(g, m int, from, to string) PrimaryMove {
		return PrimaryMove{Group: g, At: at(m), From: from, To: to}
	}
	// node 1 is the node of the primary of the point
	on := func(host string) map[int]RegisteredNode { return map[int]RegisteredNode{1: {Group: 0, Host: host}} }
	for _, c := range []struct {
		name      string
		nodes     map[int]RegisteredNode
		moves     []PrimaryMove
		now       string
		moved     []MovedPrimary
		uncertain []int
	}{
		{"the node is the primary", on("s1"), nil, "s1", nil, nil},
		{"the node is elsewhere", on("s1"), []PrimaryMove{mv(0, 20, "s1", "s3")}, "s3", []MovedPrimary{{0, "s1", "s3"}}, nil},
		{"the node is elsewhere and no record is left", on("s1"), nil, "s3", []MovedPrimary{{0, "s1", "s3"}}, nil},
		{"moved and moved back", on("s1"), []PrimaryMove{mv(0, 30, "s3", "s1"), mv(0, 20, "s1", "s3")}, "s1", nil, nil},
		{"a point taken between the start of a move and its promotion", on("s1"), []PrimaryMove{mv(0, 5, "s1", "s3")}, "s3", []MovedPrimary{{0, "s1", "s3"}}, nil},
		{"the id was given out again", on("s3"), []PrimaryMove{mv(0, 20, "s1", "s3")}, "s3", nil, []int{0}},
		{"the node and the records differ and both are elsewhere", on("s2"), []PrimaryMove{mv(0, 20, "s1", "s3")}, "s3", []MovedPrimary{{0, "s2", "s3"}}, nil},
		{"no node, the records are whole", nil, []PrimaryMove{mv(0, 20, "s1", "s3"), mv(0, 30, "s3", "s2")}, "s2", []MovedPrimary{{0, "s1", "s2"}}, nil},
		{"no node, moved back", nil, []PrimaryMove{mv(0, 20, "s1", "s3"), mv(0, 30, "s3", "s1")}, "s1", nil, nil},
		{"no node and no record after the point", nil, []PrimaryMove{mv(0, 5, "s2", "s1")}, "s1", nil, []int{0}},
		{"no node and no record at all", nil, nil, "s1", nil, []int{0}},
		{"no node, broken records, the first one left another server", nil, []PrimaryMove{mv(0, 20, "s1", "s3")}, "s2", []MovedPrimary{{0, "s1", "s2"}}, nil},
		{"no node, broken records, the first one left this server", nil, []PrimaryMove{mv(0, 20, "s1", "s3")}, "s1", nil, []int{0}},
		{"the node of another group", map[int]RegisteredNode{1: {Group: 1, Host: "s3"}}, nil, "s1", nil, []int{0}},
		{"the move of another group", on("s1"), []PrimaryMove{mv(1, 20, "s1", "s3")}, "s1", nil, nil},
	} {
		moved, uncertain := Placement(at(10), []PointNode{{NodeID: 1, GroupID: 0}}, c.nodes, c.moves, map[int]string{0: c.now})
		if !reflect.DeepEqual(moved, c.moved) || !reflect.DeepEqual(uncertain, c.uncertain) {
			t.Errorf("%s: moved %v uncertain %v, want %v %v", c.name, moved, uncertain, c.moved, c.uncertain)
		}
	}
	// only the groups of the point are asked: a group that came later and moved concerns no restore to it
	moved, uncertain := Placement(at(10), []PointNode{{NodeID: 1, GroupID: 0}}, on("s1"), []PrimaryMove{mv(1, 20, "s1", "s3")}, map[int]string{0: "s1", 1: "s3"})
	if moved != nil || uncertain != nil {
		t.Errorf("a group that the point does not have: %v %v", moved, uncertain)
	}
}

func TestMovedRefusalText(t *testing.T) {
	text := MovedRefusalText("rp1", []MovedPrimary{{0, "s1", "s3"}, {1, "s2", "s3"}, {2, "s9", "s2"}, {3, "s1", "s2"}}, []string{"s1", "s2", "s3"})
	for _, want := range []string{
		"shard group 0 ran on s1 and runs on s3",
		`kingres-cli server failover s3 --mode graceful --groups 0,1 --targets '[{"shardGroupId":0,"serverId":"s1"},{"shardGroupId":1,"serverId":"s2"}]' and, after that has ended, kingres-cli server failover s2 `,
		"a ready standby",
		"No server s9 is in the cluster now",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q does not hold %q", text, want)
		}
	}
}
