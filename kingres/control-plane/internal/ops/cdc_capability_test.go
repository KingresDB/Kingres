// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestHasCdcPackage(t *testing.T) {
	for _, c := range []struct {
		names []string
		want  bool
	}{
		{nil, false},
		{[]string{"kingres"}, false},
		{[]string{"kingres", "kingres-cdc"}, true},
		{[]string{"kingres-pg18-cdc"}, true},
		{[]string{"kingres-pg18-jit"}, false},
	} {
		var p []api.InstalledPackage
		for _, n := range c.names {
			p = append(p, api.InstalledPackage{Name: n})
		}
		if hasCdcPackage(p) != c.want {
			t.Errorf("%v: want %v", c.names, c.want)
		}
	}
}
