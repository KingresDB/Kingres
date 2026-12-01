// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
)

// N2: a copy more than 1 percent (plus a megabyte) away from its source is not trusted, and the catalog of the copy must be the one the source had.
func TestCloneCopyChecks(t *testing.T) {
	const gb = int64(1) << 30
	for _, c := range []struct {
		src, cp int64
		ok      bool
	}{
		{gb, gb, true}, {gb, gb + gb/200, true}, {gb, gb - gb/200, true}, {gb, gb + gb/50, false}, {gb, gb - gb/50, false}, {8 << 20, 7 << 20, true}, {8 << 20, 5 << 20, false}, {0, 0, true},
	} {
		if got := sizesAgree(c.src, c.cp); got != c.ok {
			t.Errorf("sizesAgree(%d, %d) = %v, want %v", c.src, c.cp, got, c.ok)
		}
	}
	a := []clonesnap.CatalogNode{{Host: "a", Port: 1, Role: "primary", Active: true}, {Host: "b", Port: 2, Role: "standby", Active: true}}
	if d := nodeDifferences(a, append([]clonesnap.CatalogNode(nil), a...)); len(d) != 0 {
		t.Errorf("equal catalogs differ: %v", d)
	}
	b := []clonesnap.CatalogNode{a[0], {Host: "b", Port: 2, Role: "primary", Active: true}}
	if d := nodeDifferences(a, b); len(d) != 2 {
		t.Errorf("a promoted node must show as missing and extra: %v", d)
	}
}

func TestCloneInputPrivateName(t *testing.T) {
	in := cloneInput{closureInput: closureInput{Nonce: "0123456789ab"}}
	p := in.private(42)
	if p != "kingres_clone_42_0123456789ab" || !importdb.HasPrefix(p) || importdb.Marker(p) != "kingres-clone:42_0123456789ab" {
		t.Errorf("the private name or its marker: %q %q", p, importdb.Marker(p))
	}
	if cloneCommitMark(p) != "clone-committed:"+p {
		t.Error("the commit mark")
	}
	if _, ok := in.choice("a", 3); ok {
		t.Error("a choice for an instance that is not in the plan")
	}
}
