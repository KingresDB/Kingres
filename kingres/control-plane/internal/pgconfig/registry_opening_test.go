// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The opening of the policy for the hidden settings of a registry entry: exactly the names that a supported and bundled entry lists, at the cluster level, with the
// value rule of the registry; every other hidden parameter stays refused.

// the settings pg_cron declares, as pg_settings reports them: all of them are superuser-only (hidden from an ordinary role).
func cronSetting(name, vartype, context string) Setting {
	return Setting{Name: name, VarType: vartype, Context: context, Category: "Customized Options"}
}

func TestRegistrySettingsOfBundledEntriesAreSettableAtTheClusterOnly(t *testing.T) {
	n := 0
	for _, e := range settingRegistry().Entries() {
		if e.Status != extregistry.StatusSupported || !e.Bundled {
			continue
		}
		for _, rs := range e.Settings {
			n++
			s := cronSetting(rs.Name, "string", "postmaster")
			c := Classify(s, true) // hidden from ordinary users
			if c.Kind != KindSettable || c.Rule == nil || c.Entry != e.Name || c.Hidden {
				t.Errorf("%s: %+v", rs.Name, c)
				continue
			}
			if len(c.Levels) != 1 || !c.Allows(LevelCluster) {
				t.Errorf("%s: levels %v", rs.Name, c.Levels)
			}
			if code, _ := CheckLevel(s, c, LevelCluster); code != "" {
				t.Errorf("%s at the cluster: %q", rs.Name, code)
			}
			for _, lv := range []string{LevelServerGroup, LevelServer, LevelDatabase} {
				if code, msg := CheckLevel(s, c, lv); code != "config_level_not_allowed" || !strings.Contains(msg, rs.Name) {
					t.Errorf("%s at %s: %q %q", rs.Name, lv, code, msg)
				}
			}
		}
	}
	if n < 4 { // cron.use_background_workers, cron.max_running_jobs, cron.database_name, pgaudit.log
		t.Fatalf("only %d settings of the bundled entries were tried", n)
	}
	for _, name := range []string{"cron.use_background_workers", "cron.max_running_jobs", "cron.database_name"} {
		if c := Classify(cronSetting(name, "string", "postmaster"), true); c.Kind != KindSettable {
			t.Errorf("%s must be settable: %+v", name, c)
		}
	}
}

func TestEveryOtherHiddenParameterStaysRefused(t *testing.T) {
	names := []string{
		// the other settings of pg_cron, hidden by the extension, and names that only look like the opened ones
		"cron.host", "cron.launch_active_jobs", "cron.log_min_messages", "cron.log_run", "cron.log_statement", "cron.max_running_jobs2", "cron.timezone", "cron.enable_superuser_jobs",
		"cron.database_name2", "cron.use_background_worker", "Cron", "cron", "pg_cron.database_name", "pgaudit.role", "hnsw.ef_search",
		// a setting that carries code, a command or a file
		"archive_command", "restore_command", "ssl_passphrase_command", "archive_library", "session_preload_libraries", "local_preload_libraries", "dynamic_library_path",
		"extension_control_path", "jit_provider", "krb_server_keyfile", "ssl_dh_params_file", "hosts_file", "ssl_ciphers", "oauth_validator_libraries",
		"kingres_shard.node_conninfo", "kingres_shard.allow_unlisted_extensions", "kingres_shard.fault_injection", "primary_conninfo",
		"future_setting", "some_ext.some_path", "x.library_path",
	}
	for _, name := range names {
		c := Classify(Setting{Name: name, VarType: "string", Context: "postmaster"}, true)
		if c.Kind == KindSettable || c.Rule != nil || len(c.Levels) != 0 {
			t.Errorf("%s: %+v", name, c)
		}
		if code, _ := CheckLevel(Setting{Name: name}, c, LevelCluster); code == "" {
			t.Errorf("%s: accepted at the cluster", name)
		}
	}
}

// An entry that is not supported, or not bundled, opens nothing; nor can an entry open what the policy refuses by name (a command, a library, a file).
func TestOnlySupportedBundledEntriesOpenAName(t *testing.T) {
	save := settingRegistry
	defer func() { settingRegistry = save }()
	four := 4
	mk := func(status string, bundled bool, name string) func() *extregistry.Registry {
		return func() *extregistry.Registry {
			f := extregistry.File{Revision: 1, Entries: []extregistry.Entry{{Name: "x", Summary: "s", Status: status, Bundled: bundled, Contrib: bundled, TestedVersion: "1", Reason: "r", SQLState: "KE001", Classes: []string{"pureTypes"}, Placement: "everywhere",
				Versions: []extregistry.MajorVersions{{Major: 18, Versions: []string{"1"}, Default: "1"}},
				Settings: []extregistry.RequiredSetting{{Name: name, AtMost: &four, Why: "w"}}}}}
			r, err := extregistry.New(f)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
	}
	for _, c := range []struct {
		status  string
		bundled bool
		name    string
		want    string // the Kind
	}{
		{extregistry.StatusSupported, true, "x.limit", KindSettable},
		{extregistry.StatusSupported, false, "x.limit", KindRefused},
		{extregistry.StatusLocalOnly, true, "x.limit", KindRefused},
		{extregistry.StatusSupported, true, "x.run_command", KindRefused},
		{extregistry.StatusSupported, true, "x.load_library", KindRefused},
		{extregistry.StatusSupported, true, "x.preload", KindRefused},
	} {
		settingRegistry = mk(c.status, c.bundled, c.name)
		if got := Classify(Setting{Name: c.name, VarType: "integer", Context: "postmaster"}, true).Kind; got != c.want {
			t.Errorf("%s bundled=%v %s: %s, want %s", c.status, c.bundled, c.name, got, c.want)
		}
	}
	settingRegistry = func() *extregistry.Registry { return nil }
	if c := Classify(Setting{Name: "cron.database_name", Context: "postmaster"}, true); c.Kind != KindRefused {
		t.Errorf("without a registry: %+v", c)
	}
}

// A setting that PostgreSQL does not hide keeps its ordinary class: the rule of the registry is only for the hidden ones (pgaudit.log is a setting of a role too).
func TestVisibleRegistrySettingsAreOrdinary(t *testing.T) {
	c := Classify(Setting{Name: "pgaudit.log", VarType: "string", Context: "superuser"}, false)
	if c.Kind != KindSettable || c.Rule != nil || !c.Allows(LevelServer) || !c.Allows(LevelDatabase) {
		t.Errorf("%+v", c)
	}
}

// noDrop says that no database is being dropped.
func noDrop(context.Context, string) (bool, error) { return false, nil }

func shardedOf(names ...string) func() (map[string]bool, error) {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return func() (map[string]bool, error) { return m, nil }
}

func TestRegistryValueRules(t *testing.T) {
	boolS := cronSetting("cron.use_background_workers", "bool", "postmaster")
	intS := cronSetting("cron.max_running_jobs", "integer", "postmaster")
	dbS := cronSetting("cron.database_name", "string", "postmaster")
	for _, c := range []struct {
		s     Setting
		value string
		ok    bool
	}{
		{boolS, "on", true}, {boolS, "TRUE", true}, {boolS, "1", true}, {boolS, "off", false}, {boolS, "false", false},
		{intS, "4", true}, {intS, "0", true}, {intS, "1", true}, {intS, "5", false}, {intS, "32", false}, {intS, "4.5", false}, {intS, "0x4", false}, {intS, "4;5", false},
		{dbS, "shop", true}, {dbS, "postgres", false}, {dbS, "template1", false}, {dbS, "kingres_system", false}, {dbS, "unsharded", false}, {dbS, "missing", false},
		{dbS, "", false}, {dbS, "Shop", false}, {dbS, "shop\nshared_preload_libraries = 'x'", false}, {dbS, "shop' --", false}, {dbS, "shop, other", false}, {dbS, strings.Repeat("a", 64), false},
	} {
		cl := Classify(c.s, true)
		if cl.Rule == nil {
			t.Fatalf("%s: not opened", c.s.Name)
		}
		r, err := Check(c.s, c.value)
		msg := ""
		if err == nil {
			msg = registryRuleProblem(context.Background(), c.s, cl, r.Text, noDrop, shardedOf("shop", "other", "kingres_system", "postgres"))
		} else {
			msg = err.Error()
		}
		if (msg == "") != c.ok {
			t.Errorf("%s = %q: allowed %v, problem %q", c.s.Name, c.value, msg == "", msg)
		}
	}
	// The database that cannot be read is never taken as one that has sharding on.
	cl := Classify(dbS, true)
	if msg := registryRuleProblem(context.Background(), dbS, cl, "shop", noDrop, func() (map[string]bool, error) { return nil, errors.New("down") }); msg == "" {
		t.Error("a database list that cannot be read must refuse the value")
	}
	// A database that has no sharding is refused, and so is one that is not listed.
	if msg := registryRuleProblem(context.Background(), dbS, cl, "plain", noDrop, shardedOf("shop")); !strings.Contains(msg, "sharding on") {
		t.Errorf("a database without sharding: %q", msg)
	}
	// The rule is not asked for a setting without one.
	if msg := registryRuleProblem(context.Background(), Setting{Name: "work_mem"}, Class{}, "x", noDrop, nil); msg != "" {
		t.Errorf("no rule: %q", msg)
	}
}

// What the policy opens is what the registry says: the reason of a refusal of any other hidden setting is still the one of today.
func TestHiddenRefusalReasonIsUnchanged(t *testing.T) {
	c := Classify(Setting{Name: "cron.log_run", Context: "postmaster"}, true)
	if c.Kind != KindRefused || c.Reason.Code != instance.ReasonSuperuserOnly {
		t.Errorf("%+v", c)
	}
}

// A database that a drop task holds is not named by cron.database_name (the other order of the drop guard): refused, also when the lookup fails.
func TestADatabaseThatIsBeingDroppedIsNotNamed(t *testing.T) {
	dbS := cronSetting("cron.database_name", "string", "postmaster")
	cl := Classify(dbS, true)
	dropping := func(_ context.Context, db string) (bool, error) { return db == "shop", nil }
	if msg := registryRuleProblem(context.Background(), dbS, cl, "shop", dropping, shardedOf("shop", "other")); !strings.Contains(msg, "drops that database") {
		t.Errorf("a database that is being dropped: %q", msg)
	}
	if msg := registryRuleProblem(context.Background(), dbS, cl, "other", dropping, shardedOf("shop", "other")); msg != "" {
		t.Errorf("another database: %q", msg)
	}
	failing := func(context.Context, string) (bool, error) { return false, errors.New("down") }
	if msg := registryRuleProblem(context.Background(), dbS, cl, "other", failing, shardedOf("other")); msg == "" {
		t.Error("a lookup that fails must refuse the value")
	}
}
