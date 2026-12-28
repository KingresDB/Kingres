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
	for _, c := range []struct {
		name      string
		moves     []PrimaryMove
		now       string
		moved     []MovedPrimary
		uncertain []int
	}{
		{"never moved", nil, "s1", nil, nil},
		{"moved after the point", []PrimaryMove{mv(0, 20, "s1", "s3")}, "s3", []MovedPrimary{{0, "s1", "s3"}}, nil},
		{"moved and moved back", []PrimaryMove{mv(0, 30, "s3", "s1"), mv(0, 20, "s1", "s3")}, "s1", nil, nil},
		{"moved twice", []PrimaryMove{mv(0, 20, "s1", "s3"), mv(0, 30, "s3", "s2")}, "s2", []MovedPrimary{{0, "s1", "s2"}}, nil},
		{"moved before the point only", []PrimaryMove{mv(0, 5, "s2", "s1")}, "s1", nil, nil},
		{"a move without a record before the last one", []PrimaryMove{mv(0, 5, "s2", "s1"), mv(0, 20, "s3", "s2")}, "s2", nil, []int{0}},
		{"a move without a record after the last one", []PrimaryMove{mv(0, 20, "s1", "s3")}, "s2", nil, []int{0}},
		{"a move without any record", []PrimaryMove{mv(0, 5, "s2", "s1")}, "s3", nil, []int{0}},
		{"the move of another group", []PrimaryMove{mv(1, 20, "s1", "s3")}, "s1", nil, nil},
	} {
		moved, uncertain := Placement(at(10), []int{0}, c.moves, map[int]string{0: c.now})
		if !reflect.DeepEqual(moved, c.moved) || !reflect.DeepEqual(uncertain, c.uncertain) {
			t.Errorf("%s: moved %v uncertain %v, want %v %v", c.name, moved, uncertain, c.moved, c.uncertain)
		}
	}
}

func TestMovedRefusalText(t *testing.T) {
	text := MovedRefusalText("rp1", []MovedPrimary{{0, "s1", "s3"}, {1, "s2", "s3"}, {2, "s9", "s2"}}, []string{"s1", "s2", "s3"})
	for _, want := range []string{
		"shard group 0 ran on s1 and runs on s3",
		`kingres-cli server failover s3 --mode graceful --groups 0,1 --targets '[{"shardGroupId":0,"serverId":"s1"},{"shardGroupId":1,"serverId":"s2"}]'`,
		"No server s9 is in the cluster now",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q does not hold %q", text, want)
		}
	}
	if strings.Contains(text, "failover s2 ") {
		t.Errorf("a command for a server that is gone: %q", text)
	}
}
