// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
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
