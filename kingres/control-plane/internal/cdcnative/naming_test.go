// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"strings"
	"testing"
)

const (
	clusterA = "3f2a9c10-7b11-4c5e-9d02-6a1b2c3d4e5f"
	clusterB = "b81d00aa-0f6e-47a7-8c3a-111122223333"
)

func TestNamesAreClusterUniqueFromTheBoundary(t *testing.T) {
	t.Cleanup(func() { SetNaming(nil, nil) })
	if got := SlotName(7); got != "kingres_cdc_7" {
		t.Fatalf("nothing set: %s", got)
	}
	if got := ReplicaID(7); got != LegacyReplicaBase+7 {
		t.Fatalf("nothing set: %d", got)
	}
	SetNaming(func() string { return clusterA }, func() (int64, bool) { return 10, true })
	if got := SlotName(9); got != "kingres_cdc_9" {
		t.Fatalf("a mirror of the old release keeps its slot: %s", got)
	}
	if got := ReplicaID(9); got != LegacyReplicaBase+9 {
		t.Fatalf("a mirror of the old release keeps its replica id: %d", got)
	}
	if got := SlotName(10); got != "kingres_cdc_3f2a9c10_10" {
		t.Fatalf("new slot: %s", got)
	}
	if got := InsertPublicationName(10); got != "kingres_cdc_3f2a9c10_10_ins" {
		t.Fatalf("second publication: %s", got)
	}
	if len(InsertPublicationName(1<<60)) > 63 {
		t.Fatal("a name must fit a PostgreSQL identifier")
	}
	a := ReplicaID(10)
	if a < DerivedReplicaMin || a >= DerivedReplicaMin+DerivedReplicaSpan || a > 4294967295 {
		t.Fatalf("replica id out of range: %d", a)
	}
	if a != ReplicaID(10) {
		t.Fatal("the replica id must be stable")
	}
	SetNaming(func() string { return clusterB }, func() (int64, bool) { return 10, true })
	if SlotName(10) == "kingres_cdc_3f2a9c10_10" || ReplicaID(10) == a {
		t.Fatal("two clusters must choose different names for the same mirror id")
	}
	// the boundary cannot be read: the old names, never a half-new one
	SetNaming(func() string { return clusterA }, func() (int64, bool) { return 0, false })
	if strings.Contains(SlotName(50), "3f2a") {
		t.Fatal("no boundary: old name")
	}
	// the cluster id is not known yet
	SetNaming(func() string { return "" }, func() (int64, bool) { return 1, true })
	if got := SlotName(50); got != "kingres_cdc_50" {
		t.Fatalf("no cluster id: %s", got)
	}
}

func TestClusterTag(t *testing.T) {
	for in, want := range map[string]string{clusterA: "3f2a9c10", "3F2A9C10-7B11-4C5E-9D02-6A1B2C3D4E5F": "3f2a9c10", "": "", "zz": "", "3f2a9c10-7b11-4c5e-9d02-6a1b2c3d4e5g": ""} {
		if got := ClusterTag(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
