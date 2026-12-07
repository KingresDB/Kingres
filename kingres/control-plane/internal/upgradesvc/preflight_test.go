// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"strconv"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

func goodFacts() Facts {
	m := &upgradestore.Manifest{Format: 1, Version: "0.3.0", MinFrom: "0.2.0", SysdbVersion: 61, InternalVersion: "1",
		Packages:   map[string]map[string]upgradestore.ManifestPlatform{"pg18": {"deb-amd64": {Main: "kingres_0.3.0+pg18-1_amd64.deb", Optional: []string{"kingres-jit_0.3.0+pg18-1_amd64.deb"}}}},
		Extensions: map[string]upgradestore.ManifestExtension{"kingres_shard": {DefaultVersion: "0.10", UpdatesFrom: "0.5"}}}
	m.ConffileChanges.Removed = []string{"oldKey"}
	m.ConffileChanges.NewMandatory = []string{"newKey"}
	srv := func(id string) ServerFacts {
		return ServerFacts{ID: id, Version: "0.2.0", Platform: "deb-amd64", Reachable: true, ServiceRunning: true, InstancesRunning: true, HelperPresent: true, HelperVersion: "0.2.0",
			StoreVerified: true, DryRunOK: true, InstalledOptional: []string{"jit"}, DiskFreeStore: 10 << 30, DiskFreeOpt: 10 << 30, DiskFreeData: 50 << 30, DataBytes: 100 << 30,
			ConfigKeys: []string{"newKey", "port"}}
	}
	pause := 8
	return Facts{Servers: []ServerFacts{srv("10.0.0.1"), srv("10.0.0.2")}, Major: 18, State: "none", InternalVersion: "1", SysdbReadableMax: 61, SignedByTrusted: true,
		ReleaseVerified: true, Manifest: m, FileSizes: map[string]int64{"a": 100 << 20, "b": 20 << 20},
		Groups:     []GroupFacts{{ID: 0, SynchronousCommit: true, StandbyInSync: true, HasSynchronousStandby: true, ExpectedPauseSeconds: &pause}},
		Extensions: []ExtensionFacts{{Database: "shop", Name: "kingres_shard", Version: "0.9"}}}
}

func statusOf(p Preflight, id string) (string, string) {
	for _, c := range p.Checks {
		if c.ID == id {
			return c.Status, c.Reason
		}
	}
	return "", ""
}

func TestAHealthyClusterPassesEveryCheckExceptTheWarnings(t *testing.T) {
	p := Evaluate(goodFacts(), "0.3.0")
	if !p.Startable || len(p.Checks) != 14 {
		t.Fatalf("%v %d %+v", p.Startable, len(p.Checks), p.Checks)
	}
	for i, c := range p.Checks {
		if want := "P" + strconv.Itoa(i+1); c.ID != want {
			t.Errorf("check %d is %s", i, c.ID)
		}
		if c.Status == "blocked" || c.Reason == "" {
			t.Errorf("%+v", c)
		}
	}
	if s, _ := statusOf(p, "P11"); s != "warning" {
		t.Errorf("the backup is a warning always: %s", s)
	}
	if len(p.Groups) != 1 || *p.Groups[0].ExpectedPauseSeconds != 8 {
		t.Errorf("%+v", p.Groups)
	}
}

func TestEveryCheckBlocksWhenItsConditionFails(t *testing.T) {
	cases := []struct {
		name, id, want string
		mod            func(*Facts)
	}{
		{"a server does not answer", "P1", "does not answer", func(f *Facts) { f.Servers[1].Reachable = false }},
		{"a server stopped on purpose", "P1", "stopped on purpose", func(f *Facts) { f.Servers[0].StoppedOnPurpose = true }},
		{"an instance is down", "P1", "not running", func(f *Facts) { f.Servers[0].InstancesRunning = false }},
		{"a failover", "P1", "failover", func(f *Facts) { f.FailoverRunning = true }},
		{"a lost lease", "P1", "lease", func(f *Facts) { f.LeaseLost = true }},
		{"no helper", "P2", "no upgrade helper", func(f *Facts) { f.Servers[0].HelperPresent = false }},
		{"no trusted signer", "P2", "no key that the servers trust", func(f *Facts) { f.SignedByTrusted = false }},
		{"no manifest", "P3", "no manifest", func(f *Facts) { f.Manifest = nil }},
		{"a server from the image", "P3", "container image", func(f *Facts) { f.Servers[0].FromImage = true }},
		{"a platform without a set", "P3", "no package", func(f *Facts) { f.Servers[0].Platform = "el9-amd64" }},
		{"files not verified", "P3", "not verified", func(f *Facts) { f.Servers[1].StoreVerified = false }},
		{"an optional package the release does not build", "P3", "does not build", func(f *Facts) { f.Servers[0].InstalledOptional = []string{"jit", "plperl"} }},
		{"the dry run", "P3", "unmet dependency", func(f *Facts) { f.Servers[0].DryRunOK, f.Servers[0].DryRunReason = false, "unmet dependency libx" }},
		{"an unknown package", "P3", "does not upgrade", func(f *Facts) { f.Servers[0].UnknownInstalled = []string{"kingres-pg18-pgvector"} }},
		{"a server is newer", "P4", "is newer", func(f *Facts) { f.Servers[0].Version = "0.4.0" }},
		{"nothing to do", "P4", "already", func(f *Facts) { f.Servers[0].Version, f.Servers[1].Version = "0.3.0", "0.3.0" }},
		{"below min_from", "P4", "at the earliest", func(f *Facts) { f.Servers[0].Version = "0.1.0" }},
		{"the internal API changes", "P4", "not possible", func(f *Facts) { f.InternalVersion = "0" }},
		{"the schema is not readable", "P4", "schema", func(f *Facts) { f.SysdbReadableMax = 50 }},
		{"mixed after another target", "P5", "mixed after", func(f *Facts) { f.State, f.StateTarget = "mixed", "0.2.5" }},
		{"a rebalance runs", "P5", "rebalance", func(f *Facts) { f.ActiveTaskKinds = []string{"rebalance"} }},
		{"a cluster restore runs", "P5", "backup.restore.cluster", func(f *Facts) { f.ActiveTaskKinds = []string{"backup.restore.cluster"} }},
		{"a table restore runs", "P5", "backup.restore.table", func(f *Facts) { f.ActiveTaskKinds = []string{"backup.restore.table"} }},
		{"a snapshot revert runs", "P5", "database.snapshot.revert", func(f *Facts) { f.ActiveTaskKinds = []string{"database.snapshot.revert"} }},
		{"check_cluster", "P6", "check_cluster", func(f *Facts) { f.CheckClusterBad = []string{"shop"} }},
		{"a critical alert", "P6", "critical", func(f *Facts) { f.CriticalAlerts = 2 }},
		{"a standby that is not in sync", "P6", "not in sync", func(f *Facts) { f.Groups[0].StandbyInSync = false }},
		{"an extension without an update path", "P7", "no update path", func(f *Facts) {
			f.Extensions = []ExtensionFacts{{Database: "d", Name: "kingres_shard", Version: "0.2"}}
		}},
		{"an extension the manifest does not know", "P7", "not in the manifest", func(f *Facts) {
			f.Extensions = []ExtensionFacts{{Database: "d", Name: "kingres_new", Version: "0.1"}}
		}},
		{"the store volume", "P8", "store", func(f *Facts) { f.Servers[0].DiskFreeStore = 1 << 20 }},
		{"opt", "P8", "/opt", func(f *Facts) { f.Servers[1].DiskFreeOpt = 1 << 20 }},
		{"the data volume", "P8", "data", func(f *Facts) { f.Servers[0].DiskFreeData = 1 << 30 }},
		{"the preload list changes", "P10", "manual procedure", func(f *Facts) { f.Manifest.PreloadChanges = true }},
		{"a key operation", "P12", "key operation", func(f *Facts) { f.KeyOpRunning = true }},
		{"a removed key of kingresd.json", "P14", "oldKey", func(f *Facts) { f.Servers[0].ConfigKeys = []string{"newKey", "oldKey"} }},
		{"a new mandatory key missing", "P14", "newKey", func(f *Facts) { f.Servers[1].ConfigKeys = []string{"port"} }},
	}
	for _, c := range cases {
		f := goodFacts()
		c.mod(&f)
		p := Evaluate(f, "0.3.0")
		st, why := statusOf(p, c.id)
		if st != "blocked" || !strings.Contains(why, c.want) {
			t.Errorf("%s: %s is %q (%s), wanted blocked with %q", c.name, c.id, st, why, c.want)
		}
		if p.Startable {
			t.Errorf("%s: the start is not refused", c.name)
		}
	}
}

func TestTheWarnings(t *testing.T) {
	f := goodFacts()
	f.Groups = append(f.Groups, GroupFacts{ID: 2, HasSynchronousStandby: false})
	f.Visibility = []VisibilityDB{{Name: "ledgerdb", Mode: "enforce"}}
	f.Extensions = append(f.Extensions, ExtensionFacts{Database: "shop", Name: "pgvector", Version: "0.7"})
	p := Evaluate(f, "0.3.0")
	for id, want := range map[string]string{"P9": "no synchronous standby", "P13": "ledgerdb", "P7": "other projects"} {
		if st, why := statusOf(p, id); st != "warning" || !strings.Contains(why, want) {
			t.Errorf("%s: %s %s", id, st, why)
		}
	}
	if !p.Startable || len(p.VisibilityDatabases) != 1 || p.Groups[1].SynchronousStandby {
		t.Errorf("%+v", p)
	}
}

// With no manifest, nothing that needs it is ok: every such check is blocked and says so.
func TestWithoutAManifestEverythingThatNeedsItIsBlocked(t *testing.T) {
	f := goodFacts()
	f.Manifest = nil
	p := Evaluate(f, "0.3.0")
	for _, id := range []string{"P3", "P4", "P7", "P10", "P14"} {
		if st, _ := statusOf(p, id); st != "blocked" {
			t.Errorf("%s is %q", id, st)
		}
	}
	if p.Startable {
		t.Error("startable without a manifest")
	}
}

// A fact that this build cannot read is a blocked check that says so; the checks that can be answered still are.
func TestFactsThatAreNotReadBlockTheStart(t *testing.T) {
	f := goodFacts()
	f.Unread = []string{"the standbys of the groups", "check_cluster()"}
	p := Evaluate(f, "0.3.0")
	if p.Startable || len(p.Checks) != 15 || p.Checks[0].ID != "P0" || p.Checks[0].Status != "blocked" ||
		!strings.Contains(p.Checks[0].Reason, "the standbys of the groups; check_cluster()") {
		t.Fatalf("%v %+v", p.Startable, p.Checks[0])
	}
	if s, _ := statusOf(p, "P3"); s == "blocked" {
		t.Error("a check that does not depend on the unread facts was blocked")
	}
	f.Unread = nil
	if p := Evaluate(f, "0.3.0"); !p.Startable || len(p.Checks) != 14 {
		t.Errorf("%v %d", p.Startable, len(p.Checks))
	}
}
