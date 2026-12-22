// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnaming

import (
	"errors"
	"testing"
)

const (
	clusterA = "3f2a9c10-7b11-4c5e-9d02-6a1b2c3d4e5f"
	clusterB = "b81d00aa-0f6e-47a7-8c3a-111122223333"
)

func TestNamesAreStoredFactsOfTheMirror(t *testing.T) {
	t.Cleanup(func() { SetNaming(nil) })
	SetNaming(nil)
	if got := SlotName(7); got != "kingres_cdc_7" {
		t.Fatalf("nothing set: %s", got)
	}
	if tag, rep, err := NewNames(7); tag != "" || rep != 0 || err != nil {
		t.Fatalf("no cluster id source: the old names: %q %d %v", tag, rep, err)
	}
	cid := clusterA
	SetNaming(func() string { return cid })
	// a mirror of the old release (read with no tag) keeps its names, whatever the cluster id is
	Remember(9, "", 0)
	if SlotName(9) != "kingres_cdc_9" || ReplicaID(9) != LegacyReplicaBase+9 {
		t.Fatalf("old mirror: %s %d", SlotName(9), ReplicaID(9))
	}
	tag, rep, err := NewNames(10)
	if err != nil || tag != "3f2a9c10" || rep < DerivedReplicaMin || rep >= DerivedReplicaMin+DerivedReplicaSpan {
		t.Fatalf("new names: %q %d %v", tag, rep, err)
	}
	Remember(10, tag, rep)
	if SlotName(10) != "kingres_cdc_3f2a9c10_10" || InsertPublicationName(10) != "kingres_cdc_3f2a9c10_10_ins" || ReplicaID(10) != rep {
		t.Fatalf("stored names: %s %d", SlotName(10), ReplicaID(10))
	}
	if len("kingres_cdc_3f2a9c10_"+"1152921504606846976"+"_ins") > 63 {
		t.Fatal("a name must fit a PostgreSQL identifier")
	}
	// the cluster id changes (a restore or a clone): the mirror keeps its names
	cid = clusterB
	if SlotName(10) != "kingres_cdc_3f2a9c10_10" || ReplicaID(10) != rep {
		t.Fatal("a stored name must not follow the cluster id")
	}
	if tag2, rep2, _ := NewNames(10); tag2 == tag || rep2 == rep {
		t.Fatal("two clusters must choose different names for the same mirror id")
	}
	// the cluster id cannot be read: a new mirror is refused, never given a guessed name
	cid = ""
	if _, _, err := NewNames(11); !errors.Is(err, ErrNamingUnavailable) {
		t.Fatalf("no cluster id: %v", err)
	}
	if err := ValidTag(); !errors.Is(err, ErrNamingUnavailable) {
		t.Fatalf("ValidTag: %v", err)
	}
	// and the old mirror still has its old names
	if SlotName(9) != "kingres_cdc_9" {
		t.Fatal("old mirror changed")
	}
}

// InsertPublicationName mirrors cdcnative's rule (the second publication of a mirror).
func InsertPublicationName(id int64) string { return SlotName(id) + "_ins" }

func TestClusterTag(t *testing.T) {
	for in, want := range map[string]string{clusterA: "3f2a9c10", "3F2A9C10-7B11-4C5E-9D02-6A1B2C3D4E5F": "3f2a9c10", "": "", "zz": "", "3f2a9c10-7b11-4c5e-9d02-6a1b2c3d4e5g": ""} {
		if got := ClusterTag(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
