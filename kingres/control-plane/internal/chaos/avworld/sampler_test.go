// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"sort"
	"testing"
)

func TestParentOf(t *testing.T) {
	// a name with spaces and parentheses must not confuse the parser
	if p, ok := ParentOf("1234 (kingresd (x) y) S 77 1234 1234 0 -1"); !ok || p != 77 {
		t.Fatalf("%d %v", p, ok)
	}
	if _, ok := ParentOf("garbage"); ok {
		t.Fatal("garbage")
	}
}

func TestDescendants(t *testing.T) {
	parent := map[int]int{10: 1, 11: 10, 12: 11, 13: 10, 20: 2, 21: 20}
	got := Descendants(parent, 10)
	sort.Ints(got)
	if len(got) != 3 || got[0] != 11 || got[1] != 12 || got[2] != 13 {
		t.Fatalf("%v: only what runs below the root is counted, other processes of the machine are not", got)
	}
}
