// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"strings"
	"testing"
)

// The extensions of a release are updated in each database that has them, on every server, and the ones that a database does not have are left alone; a database or a server that
// fails does not stop the others, and the error names each failure.
func TestUpgradeExtensionsUpdatesEveryDatabaseOnEveryServer(t *testing.T) {
	c := newFakeCluster("a", "b", "c")
	for _, id := range c.ids {
		c.ext[id].available[ExtTimepart] = "0.3"
		c.ext[id].available[ExtColumnar] = "0.3"
		c.ext[id].installed[ExtTimepart] = "0.2"
		c.ext[id].installed[ExtColumnar] = "0.2"
	}
	ctx := context.Background()
	// the fake keeps one extension table for every database: both databases see it
	if err := c.ops["a"].UpgradeExtensions(ctx, []string{"shop", "blog"}, UpgradeExtensionOrder); err != nil {
		t.Fatal(err)
	}
	for _, id := range c.ids {
		if c.ext[id].installed[ExtTimepart] != "0.3" || c.ext[id].installed[ExtColumnar] != "0.3" {
			t.Errorf("server %s: %v", id, c.ext[id].installed)
		}
		if _, there := c.ext[id].installed["kingres_ledger"]; there {
			t.Errorf("server %s: an extension that the database does not have was created", id)
		}
	}
	// a second run changes nothing and fails nowhere
	if err := c.ops["a"].UpgradeExtensions(ctx, []string{"shop"}, UpgradeExtensionOrder); err != nil {
		t.Errorf("a second run: %v", err)
	}
	// a server that is down: its error is named, the others are updated
	for _, id := range c.ids {
		c.ext[id].installed[ExtTimepart] = "0.2"
		c.ext[id].installed[ExtColumnar] = "0.2"
	}
	c.down["b"] = true
	err := c.ops["a"].UpgradeExtensions(ctx, []string{"shop"}, UpgradeExtensionOrder)
	if err == nil || !strings.Contains(err.Error(), "b:") {
		t.Fatalf("the error should name server b: %v", err)
	}
	if c.ext["a"].installed[ExtTimepart] != "0.3" || c.ext["c"].installed[ExtColumnar] != "0.3" || c.ext["b"].installed[ExtTimepart] != "0.2" {
		t.Errorf("versions: a %v, b %v, c %v", c.ext["a"].installed, c.ext["b"].installed, c.ext["c"].installed)
	}
	// the order is the guide's: the shard extension, the columnar one before the time partitions, the sketch one, the ledger
	if got := strings.Join(UpgradeExtensionOrder, ","); got != "kingres_shard,kingres_columnar,kingres_timepart,kingres_sketch,kingres_ledger" {
		t.Errorf("the order is %s", got)
	}
}
