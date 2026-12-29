// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
)

// The hold of a restore is not one that a switchover left behind.
func TestTheRepairLeavesTheHoldOfARestoreAlone(t *testing.T) {
	busy := func(m *restorestate.Marker) (failover.BusyGroups, error) {
		t.Helper()
		dir := t.TempDir()
		if m != nil {
			if err := os.MkdirAll(filepath.Dir(restorestate.MarkerPath(dir)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := restorestate.WriteMarker(dir, *m); err != nil {
				t.Fatal(err)
			}
		}
		// the ports as the loop gets them, so that the data directory is known to be the one that is read
		p := newSwitchoverRepair(nil, nil, nil, "s1", nil, nil, dir).P.(*repairPorts)
		var b failover.BusyGroups
		err := restoreBusy(&b, p.dataDir)
		return b, err
	}
	for name, c := range map[string]struct {
		m        *restorestate.Marker
		one, two bool
	}{
		"no restore":              {nil, false, false},
		"a restore of a group":    {&restorestate.Marker{RestoreID: 5, Scope: restorestate.ScopeGroup, GroupID: 1}, true, false},
		"one of the map group":    {&restorestate.Marker{RestoreID: 5, Scope: restorestate.ScopeGroup}, true, true},
		"a restore of everything": {&restorestate.Marker{RestoreID: 5, Scope: restorestate.ScopeCluster}, true, true},
	} {
		if b, err := busy(c.m); err != nil || b.Has(1) != c.one || b.Has(2) != c.two {
			t.Errorf("%s: %+v %v", name, b, err)
		}
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(restorestate.MarkerPath(dir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(restorestate.MarkerPath(dir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var b failover.BusyGroups
	if err := restoreBusy(&b, dir); err == nil {
		t.Error("a marker that cannot be read must stop the repair")
	}
}
