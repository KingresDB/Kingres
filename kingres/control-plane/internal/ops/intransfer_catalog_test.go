// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"reflect"
	"testing"
)

func TestMovedPrimaries(t *testing.T) {
	n := func(g int32, h, r string) catalogNode { return catalogNode{Group: g, Host: h, Port: 5432, Role: r} }
	private := []catalogNode{n(5, "a", "primary"), n(7, "b", "primary")} // the group numbers of the private catalog are its own
	for _, c := range []struct {
		name   string
		system []catalogNode
		want   []MovedPrimary
	}{
		{"agrees", []catalogNode{n(0, "a", "primary"), n(1, "b", "primary"), n(1, "c", "standby")}, nil},
		{"a switchover", []catalogNode{n(0, "a", "primary"), n(1, "b", "standby"), n(1, "c", "primary")}, []MovedPrimary{{Group: 1, Old: "b:5432", New: "c:5432"}}},
		{"no primary now", []catalogNode{n(0, "a", "primary"), n(1, "b", "standby")}, []MovedPrimary{{Group: 1, Old: "b:5432"}}},
		{"the old server is gone", []catalogNode{n(0, "a", "primary"), n(1, "c", "primary")}, []MovedPrimary{{Group: -1, Old: "b:5432"}}},
		{"no system catalog rows", nil, nil},
	} {
		if got := movedPrimaries(private, c.system); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}
