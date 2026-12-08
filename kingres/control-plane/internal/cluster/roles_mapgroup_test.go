// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

func li(id, port int, group int32, role string, unfinished bool) LocalInstance {
	return LocalInstance{ID: id, Port: port, Unfinished: unfinished, Role: instance.Role{Group: group, Role: role, Origin: instance.OriginOwn}}
}

// A server of a three-server cluster that runs neither the primary nor a standby of group 0 (its home instance is the primary of its own group, its standby is a copy of
// another group) has no copy of the map group: its home instance holds no record of the credential store, so the route is "none", not "home".
func TestMapGroupRouteOfAServerWithoutTheMapGroup(t *testing.T) {
	lis := []LocalInstance{li(NodeID, 5000, 2, instance.RolePrimary, false), li(instance.StandbyBaseID+1, 5001, 1, instance.RoleStandby, false)}
	if r, _ := routeMapGroup(lis, false); r != routeNone {
		t.Fatalf("route %v, want none", r)
	}
}

func TestMapGroupRouteKeepsTheOldPaths(t *testing.T) {
	std0 := li(instance.StandbyBaseID, 5002, 0, instance.RoleStandby, false)
	cases := []struct {
		name    string
		lis     []LocalInstance
		primary bool
		want    mapGroupRoute
	}{
		{"primary of group 0", []LocalInstance{li(NodeID, 5000, 0, instance.RolePrimary, false)}, true, routeHome},
		{"finished standby of group 0", []LocalInstance{li(NodeID, 5000, 2, instance.RolePrimary, false), std0}, false, routeCopy},
		{"unfinished standby of group 0", []LocalInstance{li(NodeID, 5000, 2, instance.RolePrimary, false), li(instance.StandbyBaseID, 0, 0, instance.RoleStandby, true)}, false, routeHome},
		{"group not yet known", []LocalInstance{li(NodeID, 5000, instance.GroupUnknown, instance.RolePrimary, false)}, false, routeHome},
		{"role file unreadable", []LocalInstance{li(NodeID, 5000, 2, instance.RolePrimary, false), li(instance.StandbyBaseID+1, 5001, 1, instance.RoleUnknown, false)}, false, routeHome},
		{"no instances", nil, false, routeHome},
	}
	for _, c := range cases {
		if r, got := routeMapGroup(c.lis, c.primary); r != c.want || (r == routeCopy && got.ID != std0.ID) {
			t.Errorf("%s: route %v, want %v", c.name, r, c.want)
		}
	}
}
