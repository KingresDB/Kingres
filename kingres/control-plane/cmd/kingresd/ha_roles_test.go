// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

func TestAnyGroupUnknown(t *testing.T) {
	known := cluster.LocalInstance{ID: 1, Role: instance.Role{Group: 0, Role: instance.RolePrimary}}
	unknown := cluster.LocalInstance{ID: 2, Role: instance.Role{Group: instance.GroupUnknown, Role: instance.RolePrimary}}
	if anyGroupUnknown(nil) || anyGroupUnknown([]cluster.LocalInstance{known}) {
		t.Fatal("no instance waits for a group")
	}
	if !anyGroupUnknown([]cluster.LocalInstance{known, unknown}) {
		t.Fatal("an instance without a group was not seen")
	}
}

func TestSyncRolesOnce(t *testing.T) {
	yes, no := func() bool { return true }, func() bool { return false }
	rows := []cluster.CatalogRow{{Host: "h", Port: 5432, Group: 0, Role: "primary"}}
	type result struct{ reads, syncs, afters int }
	run := func(clustered, waiting func() bool, readErr error) result {
		var r result
		syncRolesOnce(context.Background(), clustered, waiting,
			func(context.Context) ([]cluster.CatalogRow, error) { r.reads++; return rows, readErr },
			func(got []cluster.CatalogRow) {
				r.syncs++
				if len(got) != 1 || got[0].Group != 0 {
					t.Errorf("the rows of the catalog were not passed: %v", got)
				}
			},
			func(context.Context) { r.afters++ })
		return r
	}
	if got := run(yes, yes, nil); got != (result{1, 1, 1}) {
		t.Fatalf("a clustered node with an instance that waits: %+v", got)
	}
	if got := run(no, yes, nil); got != (result{}) {
		t.Fatalf("a node that is not clustered reads nothing: %+v", got)
	}
	if got := run(yes, no, nil); got != (result{}) {
		t.Fatalf("a settled server reads nothing: %+v", got)
	}
	if got := run(yes, yes, errors.New("down")); got != (result{reads: 1}) {
		t.Fatalf("a catalog that does not answer syncs nothing: %+v", got)
	}
}
