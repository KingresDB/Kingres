// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

func TestManagedRefusedAtEveryLevel(t *testing.T) {
	for _, name := range instance.ManagedNames() {
		s := Setting{Name: name, VarType: "string", Context: "postmaster"}
		c := Classify(s, false)
		if c.Kind != KindManaged || len(c.Levels) != 0 {
			t.Errorf("%s: %+v", name, c)
		}
		for _, lv := range []string{LevelCluster, LevelServerGroup, LevelServer, LevelDatabase} {
			if code, _ := CheckLevel(s, c, lv); code != "config_parameter_managed" {
				t.Errorf("%s at %s: code %q", name, lv, code)
			}
		}
	}
}

func TestRefusedParameters(t *testing.T) {
	for _, name := range []string{"archive_command", "restore_command", "ssl_passphrase_command", "dynamic_library_path", "session_preload_libraries", "local_preload_libraries", "archive_cleanup_command", "jit_provider"} {
		c := Classify(Setting{Name: name, VarType: "string", Context: "sighup"}, true)
		if c.Kind != KindRefused || !c.Hidden || c.Reason.Code == "" || c.Reason.Code == instance.ReasonSuperuserOnly {
			t.Errorf("%s: %+v", name, c)
		}
		if code, _ := CheckLevel(Setting{Name: name}, c, LevelCluster); code != "config_parameter_refused" {
			t.Errorf("%s: %q", name, code)
		}
	}
	// A superuser-only parameter that nobody listed is refused all the same (fail safe).
	if c := Classify(Setting{Name: "future_setting", Context: "sighup"}, true); c.Kind != KindRefused || c.Reason.Code != instance.ReasonSuperuserOnly {
		t.Errorf("unknown hidden parameter: %+v", c)
	}
	for _, s := range []Setting{
		{Name: "fsync", Context: "sighup"}, {Name: "full_page_writes", Context: "sighup"},
		{Name: "allow_system_table_mods", Category: "Developer Options", Context: "superuser"},
		{Name: "block_size", Context: "internal"}, {Name: "kingres_shard.fault_injection", Context: "user"},
	} {
		if c := Classify(s, false); c.Kind != KindRefused {
			t.Errorf("%s: %+v", s.Name, c)
		}
	}
}

func TestLevelsAndClusterOnly(t *testing.T) {
	tz := Classify(Setting{Name: "TimeZone", Context: "user"}, false)
	if tz.ClusterOnly == "" || tz.Allows(LevelServer) || tz.Allows(LevelServerGroup) || !tz.Allows(LevelCluster) || !tz.Allows(LevelDatabase) {
		t.Errorf("TimeZone: %+v", tz)
	}
	if code, _ := CheckLevel(Setting{Name: "TimeZone"}, tz, LevelServer); code != "config_level_not_allowed" {
		t.Errorf("code %q", code)
	}
	lt := Classify(Setting{Name: "log_timezone", Context: "sighup"}, false)
	if lt.Allows(LevelDatabase) || !lt.Allows(LevelCluster) || lt.Allows(LevelServer) {
		t.Errorf("log_timezone: %+v", lt)
	}
	wm := Classify(Setting{Name: "work_mem", Context: "user"}, false)
	for _, l := range []string{LevelCluster, LevelServerGroup, LevelServer, LevelDatabase} {
		if !wm.Allows(l) {
			t.Errorf("work_mem at %s", l)
		}
	}
	sb := Classify(Setting{Name: "shared_buffers", Context: "postmaster"}, false)
	if sb.Allows(LevelDatabase) || !sb.Allows(LevelServer) {
		t.Errorf("shared_buffers: %+v", sb)
	}
	for _, n := range []string{"kingres_shard.default_bucket_count", "kingres_shard.enable_routing", "datestyle", "lc_numeric"} {
		if ClusterOnlyReason(n) == "" {
			t.Errorf("%s should be cluster-only", n)
		}
	}
	if ClusterOnlyReason("work_mem") != "" || ClusterOnlyReason("kingres_shard.node_timeout") != "" {
		t.Error("per-server tuning must not be cluster-only")
	}
}

func TestFloors(t *testing.T) {
	if m, _, ok := Floor("max_prepared_transactions", 1); !ok || m != 1 {
		t.Error("max_prepared_transactions")
	}
	if m, _, ok := Floor("max_wal_senders", 2); !ok || m != 6 {
		t.Errorf("max_wal_senders %d", m)
	}
	if m, _, ok := Floor("max_replication_slots", 3); !ok || m != 5 {
		t.Errorf("max_replication_slots %d", m)
	}
	if _, _, ok := Floor("work_mem", 1); ok {
		t.Error("work_mem has no floor")
	}
}

func TestPickPrecedence(t *testing.T) {
	os := []Override{
		{LevelCluster, "", "1"},
		{LevelServerGroup, "rack-a", "2"},
		{LevelServer, "s1", "3"},
		{LevelServerGroup, "rack-b", "9"},
		{LevelServer, "s2", "8"},
	}
	cases := []struct {
		server, group, want string
		ok                  bool
	}{
		{"s1", "rack-a", "3", true}, // server beats group beats cluster
		{"s3", "rack-a", "2", true},
		{"s3", "", "1", true},
		{"s3", "rack-c", "1", true},
		{"s2", "rack-b", "8", true},
	}
	for _, c := range cases {
		o, ok := Pick(os, c.server, c.group)
		if ok != c.ok || o.Value != c.want {
			t.Errorf("%s/%s: %v %v", c.server, c.group, o, ok)
		}
	}
	if _, ok := Pick(os[1:2], "s9", ""); ok {
		t.Error("a group override applies to no server without a group")
	}
	if _, ok := Pick(nil, "s", "g"); ok {
		t.Error("no overrides")
	}
}

// The settings of pg_stat_statements are the operator's: max and save need a restart or a reload and are set at the three file levels, track and the
// other session settings may also be set for a database. None is managed or refused (the library itself is loaded through the managed
// shared_preload_libraries, which cannot be set), and none must be equal on every server.
func TestStatStatementsSettingsAreSettable(t *testing.T) {
	for _, s := range []Setting{
		{Name: "pg_stat_statements.max", Context: "postmaster"},
		{Name: "pg_stat_statements.save", Context: "sighup"},
		{Name: "pg_stat_statements.track", Context: "superuser"},
		{Name: "pg_stat_statements.track_utility", Context: "superuser"},
		{Name: "pg_stat_statements.track_planning", Context: "superuser"},
	} {
		c := Classify(s, false)
		if c.Kind != KindSettable || c.ClusterOnly != "" || !c.Allows(LevelCluster) || !c.Allows(LevelServerGroup) || !c.Allows(LevelServer) {
			t.Errorf("%s: %+v", s.Name, c)
		}
		if Dropped(s.Name) {
			t.Errorf("%s is dropped", s.Name)
		}
		if want := s.Context == "superuser"; c.Allows(LevelDatabase) != want {
			t.Errorf("%s at database level: %v", s.Name, c.Allows(LevelDatabase))
		}
	}
	// the library list that loads the extension stays managed
	if c := Classify(Setting{Name: "shared_preload_libraries", Context: "postmaster"}, false); c.Kind != KindManaged {
		t.Errorf("shared_preload_libraries: %+v", c)
	}
}

// The escape hatch of the extension registry is never set from the configuration of the cluster: it is visible to every user and a superuser may set it, so only the
// policy keeps it out. The name is looked up in lower case, so a spelling with capitals is refused too, and the refusal is the same at every level a request can name
// (cluster, server group, server and database); the contexts of the two settings are the ones that kingres_shard gives them.
func TestTheEscapeHatchOfTheExtensionRegistryIsRefused(t *testing.T) {
	for _, tc := range []struct{ name, context string }{
		{"kingres_shard.allow_unlisted_extensions", "superuser"}, {"kingres_shard.fixture_extensions", "postmaster"},
		{"Kingres_Shard.Allow_Unlisted_Extensions", "superuser"}, {"KINGRES_SHARD.FIXTURE_EXTENSIONS", "postmaster"},
	} {
		for _, hidden := range []bool{false, true} {
			set := Setting{Name: tc.name, VarType: "bool", Context: tc.context}
			c := Classify(set, hidden)
			if c.Kind != KindRefused || c.Reason.Code == "" {
				t.Errorf("%s (hidden %v): %+v", tc.name, hidden, c)
			}
			for _, lv := range []string{LevelCluster, LevelServerGroup, LevelServer, LevelDatabase} {
				if code, _ := CheckLevel(set, c, lv); code != "config_parameter_refused" {
					t.Errorf("%s at the %s level: %q", tc.name, lv, code)
				}
			}
		}
	}
}

// Issue 54 (ADR 0064, amendment of 0.5.5): kingres_shard.serializable_across_groups is a superuser setting of the sharding extension that PostgreSQL does not
// hide. It is set for the cluster or for a database, never for one server or one server group: one weaker server undermines refuse.
func TestSerializableAcrossGroupsIsClusterOnly(t *testing.T) {
	s := Setting{Name: "kingres_shard.serializable_across_groups", Context: "superuser", VarType: "enum"}
	c := Classify(s, false)
	if c.Kind != KindSettable || c.ClusterOnly == "" || !c.Allows(LevelCluster) || !c.Allows(LevelDatabase) || c.Allows(LevelServer) || c.Allows(LevelServerGroup) {
		t.Fatalf("%+v", c)
	}
	for _, l := range []string{LevelServer, LevelServerGroup} {
		if code, _ := CheckLevel(s, c, l); code != "config_level_not_allowed" {
			t.Errorf("%s: code %q", l, code)
		}
	}
	for _, l := range []string{LevelCluster, LevelDatabase} {
		if code, msg := CheckLevel(s, c, l); code != "" {
			t.Errorf("%s: %s %s", l, code, msg)
		}
	}
	if ClusterOnlyReason("Kingres_Shard.Serializable_Across_Groups") == "" {
		t.Error("the lookup is case-insensitive")
	}
	if Dropped(s.Name) {
		t.Error("a stored value must not be dropped")
	}
}

// Issue 99 (ADR 0085): enforce is not part of this release and the refusal says so; the other values are left to the check of PostgreSQL's own list.
func TestEnforceIsRefusedByName(t *testing.T) {
	const name = "kingres_shard.serializable_across_groups"
	for _, v := range []string{"enforce", " Enforce "} {
		if msg := absentValueProblem(name, v); !strings.Contains(msg, "not available in this release") {
			t.Errorf("%q: %q", v, msg)
		}
	}
	for _, c := range [][2]string{{name, "refuse"}, {name, "warn"}, {name, "allow"}, {"work_mem", "enforce"}} {
		if msg := absentValueProblem(c[0], c[1]); msg != "" {
			t.Errorf("%s = %s: %q", c[0], c[1], msg)
		}
	}
}
