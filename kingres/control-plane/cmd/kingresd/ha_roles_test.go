// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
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
			func(context.Context) { r.afters++ }, nil)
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

func TestRoleReadErrLogger(t *testing.T) {
	var buf bytes.Buffer
	f := roleReadErrLogger(slog.New(slog.NewTextHandler(&buf, nil)))
	for i := 0; i < roleReadErrRepeat+1; i++ {
		f(errors.New("down"))
	}
	if n := strings.Count(buf.String(), "level=WARN"); n != 2 {
		t.Fatalf("a repeated error logs once per %d passes: %d lines\n%s", roleReadErrRepeat, n, buf.String())
	}
	f(errors.New("other"))
	if n := strings.Count(buf.String(), "level=WARN"); n != 3 {
		t.Fatalf("a changed error logs at once: %d lines", n)
	}
	if roleReadErrLogger(nil) != nil {
		t.Fatal("no logger, no function")
	}
}
