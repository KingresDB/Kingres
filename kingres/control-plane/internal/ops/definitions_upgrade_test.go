// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import "testing"

// The two kinds of phase 19 are registered whether or not the build has a backend, and the engine accepts the whole list of definitions.
func TestTheUpgradeKindsAreRegistered(t *testing.T) {
	o := &Ops{}
	got := map[string]bool{}
	for _, d := range o.Definitions() {
		got[d.Kind] = true
	}
	for _, k := range []string{"cluster.upgrade", "upgrade.fetch"} {
		if !got[k] {
			t.Errorf("%s is not registered", k)
		}
	}
}
