// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// A parameter that kingresd sets for each instance differs inside a group by design and is not reported as differing (issue 80); a managed
// parameter that must be equal in a group, and an ordinary parameter, still are.
func TestDifferingInGroupLeavesOutThePerInstanceParameters(t *testing.T) {
	servers := []srv{{ID: "a", Group: "g0"}, {ID: "b", Group: "g0"}}
	sn := &snapshot{servers: servers, states: map[string]*StateResponse{}, metaBy: map[string]Setting{}, hidden: map[string]bool{}}
	for _, name := range []string{"synchronous_standby_names", "primary_conninfo", "primary_slot_name", "port", "wal_level", "work_mem"} {
		sn.states["a"] = addSetting(sn.states["a"], name, "x")
		sn.states["b"] = addSetting(sn.states["b"], name, "y")
	}
	l := &Leader{}
	want := map[string]bool{"synchronous_standby_names": false, "primary_conninfo": false, "primary_slot_name": false, "port": false, "wal_level": true, "work_mem": true}
	for name, differs := range want {
		got := l.parameter(sn, Setting{Name: name, Context: "postmaster", VarType: "string"}).DiffersInGroup
		if got != differs {
			t.Errorf("%s: differsInGroup %v, want %v", name, got, differs)
		}
	}
}

func addSetting(st *StateResponse, name, v string) *StateResponse {
	if st == nil {
		st = &StateResponse{}
	}
	st.Settings = append(st.Settings, Setting{Name: name, Setting: v})
	return st
}

func TestPerInstanceManagedAreManaged(t *testing.T) {
	for n := range instance.PerInstanceManaged {
		if _, ok := instance.ManagedParameters[n]; !ok {
			t.Errorf("%s is listed as managed per instance and is not a managed parameter", n)
		}
	}
}
