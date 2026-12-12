// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestSummaryOfTakesTheDataDisk(t *testing.T) {
	cpu, used, total := 12.5, int64(2<<30), int64(8<<30)
	du, dt, other := int64(10), int64(100), int64(5)
	res := api.ServerResources{
		CPU:    api.CPUUsage{UsagePercent: &cpu},
		Memory: api.MemoryUsage{UsedBytes: &used, TotalBytes: &total},
		Disks:  []api.DiskUsage{{Purpose: "other", UsedBytes: &other, TotalBytes: &other}, {Purpose: "data", UsedBytes: &du, TotalBytes: &dt}},
	}
	got := summaryOf(res)
	if got.CPUUsagePercent == nil || *got.CPUUsagePercent != 12.5 || *got.MemoryUsedBytes != used || *got.MemoryTotalBytes != total || *got.DiskUsedBytes != 10 || *got.DiskTotalBytes != 100 {
		t.Fatalf("summary %+v", got)
	}
	if empty := summaryOf(api.ServerResources{}); empty.CPUUsagePercent != nil || empty.DiskUsedBytes != nil {
		t.Fatalf("a server that measures nothing must stay null: %+v", empty)
	}
}

// A server asks the others for their resources through the gather call (C07): the operation must be one a server may be asked to run.
func TestResourcesOfAServerAreGatherable(t *testing.T) {
	if !gatherable["getThisServerResources"] {
		t.Fatal("getThisServerResources is not gatherable: the resources of the other servers would stay null")
	}
	if _, ok := operationByID("getThisServerResources"); !ok {
		t.Fatal("the operation is not in the table")
	}
}
