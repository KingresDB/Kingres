// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"reflect"
	"testing"
)

func TestWithOwnPeer(t *testing.T) {
	cases := []struct {
		name     string
		recorded []string
		want     []string
		missing  bool
	}{
		{"single server, nothing recorded", nil, []string{"kingres-1"}, true},
		{"already named", []string{"kingres-1", "kingres-2"}, []string{"kingres-1", "kingres-2"}, false},
		{"peers without self are kept", []string{"kingres-2", "kingres-3"}, []string{"kingres-1", "kingres-2", "kingres-3"}, true},
	}
	for _, c := range cases {
		got, missing := withOwnPeer(c.recorded, "kingres-1")
		if !reflect.DeepEqual(got, c.want) || missing != c.missing {
			t.Errorf("%s: got %v %v, want %v %v", c.name, got, missing, c.want, c.missing)
		}
	}
}

// The own entry is limited to the service role for the single server and the roles survive the refresh of the addresses (review of 0.4.1, H1).
func TestOwnEntryLimitIsKeptByTheRefresh(t *testing.T) {
	if got := limitFor("a", []string{"kingresd"}, "a"); len(got) != 1 {
		t.Errorf("own: %v", got)
	}
	if got := limitFor("a", []string{"kingresd"}, "b"); got != nil {
		t.Errorf("another server: %v", got)
	}
	if got := limitFor("", []string{"kingresd"}, ""); got != nil {
		t.Errorf("none: %v", got)
	}
	old := instance.NodeTrust{Peers: []instance.NodePeer{{ServerID: "a", CIDRs: []string{"10.0.0.1/32"}, Roles: []string{"kingresd"}}}}
	next, changed := refreshPlan(old, map[string][]string{"a": {"10.0.0.9/32"}})
	if len(changed) != 1 || len(next.Peers[0].Roles) != 1 || next.Peers[0].Roles[0] != "kingresd" {
		t.Errorf("the refresh dropped the limit: %+v %v", next, changed)
	}
}
