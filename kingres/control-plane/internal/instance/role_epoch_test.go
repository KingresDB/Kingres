// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"io"
	"log/slog"
	"os"
	"testing"
)

// A rewrite of a primary's role never loses or lowers its epoch; a change to standby drops it.
func TestWriteRoleKeepsEpoch(t *testing.T) {
	m := &Manager{root: t.TempDir(), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	dir, err := m.Dir(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(r Role) Role {
		t.Helper()
		if err := m.WriteRole(1, r); err != nil {
			t.Fatal(err)
		}
		got, _, err := m.RoleOf(1)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	write(Role{Group: GroupUnknown, Role: RolePrimary, Origin: OriginOwn, Epoch: 2})
	if got := write(Role{Group: 0, Role: RolePrimary, Origin: OriginOwn}); got.Epoch != 2 {
		t.Fatalf("the group was named: epoch %d", got.Epoch)
	}
	if got := write(Role{Group: 0, Role: RolePrimary, Origin: OriginCopy, Term: 7, Epoch: 1}); got.Epoch != 2 {
		t.Fatalf("an older epoch was written over a newer one: %d", got.Epoch)
	}
	if got := write(Role{Group: 0, Role: RoleStandby, Origin: OriginCopy}); got.Epoch != 0 {
		t.Fatalf("a standby has no epoch: %d", got.Epoch)
	}
	if got := write(Role{Group: 0, Role: RolePrimary, Origin: OriginCopy}); got.Epoch != 0 {
		t.Fatalf("a standby that becomes primary starts without an epoch: %d", got.Epoch)
	}
}
