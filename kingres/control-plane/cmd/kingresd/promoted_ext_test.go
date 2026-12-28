// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import "testing"

func TestPromotionBlocker(t *testing.T) {
	here := shardPackage{library: "0.6.0", def: "0.15", installed: "0.15"}
	for _, c := range []struct {
		name    string
		there   shardPackage
		blocked bool
	}{
		{"same release, database behind: brought up after the promotion", shardPackage{"0.6.0", "0.15", "0.14"}, false},
		{"same release, database current", shardPackage{"0.6.0", "0.15", "0.15"}, false},
		{"older release", shardPackage{"0.5.6", "0.14", "0.14"}, true},
		{"newer release", shardPackage{"0.7.0", "0.16", "0.15"}, true},
		{"same library, another package, database at the version of here", shardPackage{"0.6.0", "0.16", "0.15"}, false},
		{"same library, another package, database behind", shardPackage{"0.6.0", "0.14", "0.14"}, true},
		{"no extension", shardPackage{}, false},
	} {
		if got := promotionBlocker("b", here, c.there); (got != "") != c.blocked {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}
