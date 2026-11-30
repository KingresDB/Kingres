// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import "testing"

// Phase 19, step "Switch the routing settings off": the five settings of kingres_shard that route a statement (the list of the upgrade manifest) are carried by the
// configuration push of phase 13 at the level of the whole cluster, so the run sets them off on every server with one config.apply and sets the recorded values back
// with another. The contexts are the ones of the extension (PGC_SUSET for enable_routing, PGC_USERSET for the others, so none needs a restart: the push is a reload).
func TestTheRoutingSettingsOfTheUpgradeAreCarriedByTheConfigurationPush(t *testing.T) {
	contexts := map[string]string{
		"kingres_shard.enable_routing":                 "superuser",
		"kingres_shard.enable_bulk_routing":            "user",
		"kingres_shard.enable_copy_routing":            "user",
		"kingres_shard.enable_schema_routing":          "user",
		"kingres_shard.enable_colocated_insert_select": "user",
	}
	for name, ctx := range contexts {
		s := Setting{Name: name, Context: ctx, VarType: "bool"}
		c := Classify(s, false)
		if c.Kind != KindSettable || !c.Allows(LevelCluster) {
			t.Errorf("%s: %+v", name, c)
		}
		if Dropped(name) {
			t.Errorf("%s is dropped from a push", name)
		}
	}
	// enable_routing must be equal on every server: a push at the cluster level is the one that keeps it so, and a level below it is refused
	c := Classify(Setting{Name: "kingres_shard.enable_routing", Context: "superuser"}, false)
	if c.ClusterOnly == "" || c.Allows(LevelServer) || c.Allows(LevelServerGroup) {
		t.Errorf("enable_routing is cluster-only: %+v", c)
	}
	// the other four may differ by server, and a database level exists for the ones a role may set
	if c := Classify(Setting{Name: "kingres_shard.enable_bulk_routing", Context: "user"}, false); c.ClusterOnly != "" || !c.Allows(LevelServer) {
		t.Errorf("enable_bulk_routing: %+v", c)
	}
}
