// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"strings"
	"testing"
)

// The extensions of the registry that are installed get the package check on every server and are updated to the default version of the package; one whose package is not as the
// registry says is not updated and is named, and the others are; the extensions of the project are not touched by this path.
func TestTheThirdPartyExtensionsAreCheckedAndUpdated(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	ctx := context.Background()
	for _, s := range c.cp.states {
		s.Installed["fx_pure"] = extInstalled{Version: "1.0", Schema: "public"}
		s.Installed["fx_files"] = extInstalled{Version: "1.0", Schema: "public"}
		s.Available["fx_pure"], s.Available["fx_files"] = "9.9", "9.9"
	}
	// fx_files has bundled files that must match the registry: server b has a damaged one
	c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = "ff"
	err := c.leader().UpgradeThirdParty(ctx, []string{"shop"})
	if err == nil || !strings.Contains(err.Error(), "fx_files") || !strings.Contains(err.Error(), "on b") || strings.Contains(err.Error(), "fx_pure") {
		t.Fatalf("%v", err)
	}
	if v := c.cp.states["a"].Installed["fx_pure"].Version; v != "9.9" {
		t.Errorf("fx_pure was not updated: %s", v)
	}
	if v := c.cp.states["a"].Installed["fx_files"].Version; v != "1.0" {
		t.Errorf("fx_files was updated with a damaged package on a server: %s", v)
	}
	if v := c.cp.states["a"].Installed["kingres_shard"].Version; v != "0.8" {
		t.Errorf("an extension of the project was touched by the third-party path: %s", v)
	}
	// the package is repaired: the second run updates it, and a third run finds nothing to do
	c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = dGood
	if err := c.leader().UpgradeThirdParty(ctx, []string{"shop"}); err != nil {
		t.Fatal(err)
	}
	if v := c.cp.states["b"].Installed["fx_files"].Version; v != "9.9" {
		t.Errorf("fx_files on b: %s", v)
	}
	if err := c.leader().UpgradeThirdParty(ctx, []string{"shop"}); err != nil {
		t.Errorf("a third run: %v", err)
	}
}
