// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"encoding/json"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The task that removes or detaches a server that has no instance running says so in its input (serverDown, choice 7 of the design of phase 23), and the exclusion
// rules read exactly that field: such a task is in no row of the layout set, so a closure of a database never holds up the removal of a dead server. A server that
// runs is in the layout set as before.
func TestServerRemoveAndLeaveOfADownServerCarryServerDown(t *testing.T) {
	down := removalFacts{Known: true, Servers: 3, Dead: true}
	up := removalFacts{Known: true, Servers: 3}
	for _, tc := range []struct {
		name   string
		kind   string
		input  any
		wantIn bool // in the layout set S
	}{
		{"remove of a server that is down", KindRemove, removeInputFor("db2", down), false},
		{"remove of a server that runs", KindRemove, removeInputFor("db2", up), true},
		{"leave of a server that is down", KindLeave, leaveInputFor("db2", down, true), false},
		{"leave of a server that runs", KindLeave, leaveInputFor("db2", up, false), true},
	} {
		raw, err := json.Marshal(tc.input)
		if err != nil {
			t.Fatal(err)
		}
		if got := task.InLayoutSet(tc.kind, raw); got != tc.wantIn {
			t.Errorf("%s: InLayoutSet(%s) = %v, want %v", tc.name, raw, got, tc.wantIn)
		}
	}
	if in := removeInputFor("db2", down); in.ServerID != "db2" || !in.ServerDown {
		t.Errorf("%+v", in)
	}
	if in := leaveInputFor("db2", down, true); in.ServerID != "db2" || !in.Force || !in.ServerDown {
		t.Errorf("%+v", in)
	}
}
