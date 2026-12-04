// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package standby

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The kill of kingresd in the middle of a creation can leave the directory of the standby with no valid marker. instance.Manager.Exists does not see it, and
// InitStandby used to refuse it ("instance already exists") on every reconcile for ever. The leftover is removed and the creation goes on.
func TestACreationCutOffBeforeTheMarkerIsMadeAgain(t *testing.T) {
	a, m, _, _ := fakeAgent(t)
	const id = 101
	dir, _ := m.Dir(id)
	if err := m.WriteRole(id, instance.Role{Group: 1, Role: instance.RoleStandby, Origin: instance.OriginCopy}); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkCopyUnfinished(id); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{metaFile, instance.MarkerName} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if m.Exists(id) {
		t.Fatal("the setup still has a marker")
	}
	if err := a.removeHalfMade(id); err != nil {
		t.Fatalf("removeHalfMade = %v; the leftover of a cut-off creation must be removed", err)
	}
	if _, serr := os.Lstat(dir); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("the directory is still there: %v", serr)
	}
}

// A directory with a record file of the standby (it was registered) but no valid marker is not removed: the state is not known, so the removal fails closed.
func TestADirectoryWithARecordButNoMarkerIsKept(t *testing.T) {
	a, m, _, data := fakeAgent(t)
	const id = 101
	dir, _ := m.Dir(id)
	if err := m.WriteRole(id, instance.Role{Group: 1, Role: instance.RoleStandby, Origin: instance.OriginCopy}); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkCopyUnfinished(id); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, instance.MarkerName)); err != nil {
		t.Fatal(err)
	}
	if err := a.removeHalfMade(id); !errors.Is(err, ErrNotProvedStandby) {
		t.Fatalf("removeHalfMade = %v; want ErrNotProvedStandby", err)
	}
	for _, p := range []string{filepath.Join(data, "PG_VERSION"), filepath.Join(dir, metaFile)} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s was removed: %v", p, err)
		}
	}
}

// A directory that is not proved (a standby's data with no mark and no standby.signal) stays, and the removal says why.
func TestADirectoryWithAnUnknownStateIsKept(t *testing.T) {
	a, m, _, data := fakeAgent(t)
	const id = 101
	dir, _ := m.Dir(id)
	for _, f := range []string{metaFile, instance.MarkerName} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.removeHalfMade(id); !errors.Is(err, ErrNotProvedStandby) {
		t.Fatalf("removeHalfMade = %v; want ErrNotProvedStandby", err)
	}
	if _, err := os.Stat(filepath.Join(data, "PG_VERSION")); err != nil {
		t.Fatalf("the data was removed: %v", err)
	}
}
