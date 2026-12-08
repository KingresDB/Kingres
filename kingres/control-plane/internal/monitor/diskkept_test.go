// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor_test

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
)

// diskSpaceLow names the snapshots and the kept states of the server, largest first, as the things to delete (phase 23, 12.4).
func TestDiskSpaceLowNamesTheSnapshots(t *testing.T) {
	kept := []monitor.KeptReading{
		{Database: "shop", ID: 1, Label: "small", Bytes: 100},
		{Database: "shop", ID: 2, BeforeGoBack: true, Bytes: 9000},
		{Database: "blog", ID: 3, Label: "mid", Bytes: 500},
	}
	conds, _ := monitor.Evaluate(monitor.Readings{Host: "h", InstanceUp: true, DiskUsedPercent: p(96), Kept: kept})
	if len(conds) != 1 || conds[0].Kind != "diskSpaceLow" {
		t.Fatalf("conditions: %v", conds)
	}
	m := conds[0].Message
	for _, want := range []string{"state kept before a going back 2 of database shop", "snapshot 3 of database blog", "snapshot 1 of database shop", "9600 bytes"} {
		if !strings.Contains(m, want) {
			t.Errorf("the message lacks %q: %s", want, m)
		}
	}
	if strings.Index(m, "2 of database shop") > strings.Index(m, "3 of database blog") || strings.Index(m, "3 of database blog") > strings.Index(m, "1 of database shop") {
		t.Errorf("not largest first: %s", m)
	}
	// Without snapshots the text is the old one.
	conds, _ = monitor.Evaluate(monitor.Readings{Host: "h", InstanceUp: true, DiskUsedPercent: p(96)})
	if conds[0].Message != "The data disk of server h is 96% full." {
		t.Errorf("the plain message changed: %q", conds[0].Message)
	}
	// Only the first five are named.
	var many []monitor.KeptReading
	for i := 1; i <= 8; i++ {
		many = append(many, monitor.KeptReading{Database: "d", ID: int64(i), Bytes: int64(i)})
	}
	conds, _ = monitor.Evaluate(monitor.Readings{Host: "h", InstanceUp: true, DiskUsedPercent: p(92), Kept: many})
	if !strings.Contains(conds[0].Message, "and 3 more") {
		t.Errorf("the count of the rest: %s", conds[0].Message)
	}
}
