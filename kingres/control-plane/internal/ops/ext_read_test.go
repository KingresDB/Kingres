// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func blockerCodes(bl []api.SwitchBlocker) string {
	var c []string
	for _, b := range bl {
		c = append(c, b.Code)
	}
	return strings.Join(c, ",")
}

func plan(t *testing.T, c *extCluster, name, state string) api.ExtensionSwitchPlan {
	t.Helper()
	p, err := c.leader().PlanSwitch(context.Background(), "shop", name, api.ExtensionSwitchPlanRequest{State: state})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCatalogIsTheRegistry(t *testing.T) {
	c := newExtCluster(t, "a")
	cat := c.leader().ExtensionCatalog()
	if cat.Revision != c.leader().registry().Revision() || len(cat.Items) != len(c.leader().registry().Entries()) {
		t.Fatalf("catalog %s with %d items", cat.Revision, len(cat.Items))
	}
	byName := map[string]api.ExtensionCatalogEntry{}
	for _, e := range cat.Items {
		byName[e.Name] = e
	}
	if r := byName["fx_refused"]; r.Status != "refused" || r.Compatibility.Colour != "red" || r.Overlaps == nil || *r.Overlaps != "sharding" || r.Bundled || r.SQLState == nil || *r.SQLState != "KE002" {
		t.Errorf("refused entry %+v", r)
	}
	if e := byName["fx_files"]; !e.Bundled || e.TestedVersion == nil || *e.TestedVersion != "1.0" || len(e.Versions) != 1 || e.Versions[0].DefaultVersion != "1.0" {
		t.Errorf("fx_files %+v", e)
	}
	if e := byName["fx_preload"]; !e.NeedsPreload || len(e.PreloadLibraries) != 1 || e.PreloadRank == nil || *e.PreloadRank != 5 {
		t.Errorf("fx_preload %+v", e)
	}
	if e := byName["fx_free"]; e.Compatibility.Colour != "amber" || len(e.Compatibility.Limits) != 1 {
		t.Errorf("fx_free %+v", e.Compatibility)
	}
	// The description and the conflicts between extensions reach the answer, from either side; an entry without any has an empty list, never null.
	if e := byName["fx_pure"]; e.Description != "A pure fixture: types and functions only." || len(e.ExtensionConflicts) != 1 || e.ExtensionConflicts[0].Name != "fx_files" || e.ExtensionConflicts[0].Text != "Both do the same fixture job." {
		t.Errorf("fx_pure description and conflicts %+v", e)
	}
	if e := byName["fx_files"]; len(e.ExtensionConflicts) != 1 || e.ExtensionConflicts[0].Name != "fx_pure" {
		t.Errorf("fx_files conflicts %+v", e.ExtensionConflicts)
	}
	if e := byName["fx_free"]; e.ExtensionConflicts == nil || len(e.ExtensionConflicts) != 0 {
		t.Errorf("an entry without conflicts has an empty list: %#v", e.ExtensionConflicts)
	}
	if e, err := c.leader().ExtensionCatalogEntry("fx_pure"); err != nil || e.Name != "fx_pure" || len(e.ExtensionConflicts) != 1 {
		t.Errorf("entry: %+v %v", e, err)
	}
	_, err := c.leader().ExtensionCatalogEntry("nope")
	wantCode(t, err, problem.NotFound)
}

func TestPlanOnAcceptsAPureBundledExtension(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	p := plan(t, c, "fx_pure", "on")
	if !p.Allowed || len(p.Blockers) != 0 || p.Version == nil || *p.Version != "1.0" || p.RestartPlan != nil {
		t.Fatalf("plan %+v", p)
	}
	for _, ch := range p.Checks {
		if ch.State == "failed" {
			t.Errorf("check %+v failed", ch)
		}
	}
}

func TestPlanBlockers(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(c *extCluster)
		ext    string
		state  string
		want   string
		sqlst  string
		allow  bool
		escape bool
	}{
		{"unlisted", nil, "not_in_registry", "on", blkNotListed, "KE001", false, false},
		{"unlisted with the escape hatch", nil, "not_in_registry", "on", "", "", true, true},
		{"refused", nil, "fx_refused", "on", blkRefused, "KE002", false, false},
		{"refused stays refused with the escape hatch", nil, "fx_refused", "on", blkRefused, "KE002", false, true},
		{"not bundled", nil, "fx_unbundled", "on", blkNotBundled, "KE001", false, false},
		{"already installed", func(c *extCluster) { c.install("fx_pure", "1.0") }, "fx_pure", "on", blkInstalled, "", false, false},
		{"package missing on one server", func(c *extCluster) { delete(c.cp.states["b"].Available, "fx_pure") }, "fx_pure", "on", blkPackage, "KE004", false, false},
		{"file missing", func(c *extCluster) { c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = "" }, "fx_files", "on", blkFilesMissing, "KE004", false, false},
		{"file differs", func(c *extCluster) { c.cp.states["a"].Digests["$extdir/fx_files/fx_files.control"] = dBad }, "fx_files", "on", blkFilesDiffer, "KE003", false, false},
		{"servers have different versions", func(c *extCluster) { c.cp.states["b"].Available["fx_pure"] = "2.0" }, "fx_pure", "on", blkVersionDiffer, "KE003", false, false},
		{"library not loaded", func(c *extCluster) { c.cp.states["b"].Preload = []string{"kingres_shard"} }, "fx_preload", "on", blkLibrary, "KE004", false, false},
		{"requirement missing", nil, "fx_req", "on", blkRequirement, "KE004", false, false},
		{"a setting that the extension needs has another value", func(c *extCluster) { c.cp.states["b"].Settings["fxlib.mode"] = "off" }, "fx_preload", "on", blkRequirement, "KE004", false, false},
		{"the setting is not known where the library is not loaded: the library is the blocker", func(c *extCluster) {
			c.cp.states["b"].Preload = []string{"kingres_shard"}
			delete(c.cp.states["b"].Settings, "fxlib.mode")
		}, "fx_preload", "on", blkLibrary, "KE004", false, false},
		{"feature in use", func(c *extCluster) {
			c.cp.features["sharding"] = featureUse{Known: true, Count: 12, Objects: []string{"public.orders"}}
		}, "fx_free", "on", blkFeatureInUse, "KE006", false, false},
		{"feature in use but the extension does not need it free", func(c *extCluster) {
			c.cp.features["sharding"] = featureUse{Known: true, Count: 12}
		}, "fx_pure", "on", "", "", true, false},
		{"feature locked by an installed extension", func(c *extCluster) { c.install("fx_locker", "1.0") }, "fx_free", "on", "", "", true, false},
		{"server unreachable", func(c *extCluster) { c.cp.down["b"] = true }, "fx_pure", "on", blkUnreachable, "KE004", false, false},
		{"off, not installed", nil, "fx_pure", "off", blkNotInstalled, "", false, false},
		{"off, dependents", func(c *extCluster) {
			c.install("fx_pure", "1.0")
			c.cp.deps["fx_pure"] = []api.ExtensionDependent{{Kind: "column", Name: "table t column c"}}
		}, "fx_pure", "off", blkDependents, "KE008", false, false},
		{"off, nothing depends", func(c *extCluster) { c.install("fx_pure", "1.0") }, "fx_pure", "off", "", "", true, false},
		{"off, an extension of KingresDB", nil, "kingres_shard", "off", blkRefused, "KE002", false, false},
		{"off, server unreachable", func(c *extCluster) { c.install("fx_pure", "1.0"); c.cp.down["b"] = true }, "fx_pure", "off", blkUnreachable, "KE004", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newExtCluster(t, "a", "b")
			c.leader().ExtAllowUnlisted = tc.escape
			if tc.setup != nil {
				tc.setup(c)
			}
			p := plan(t, c, tc.ext, tc.state)
			if p.Allowed != tc.allow {
				t.Fatalf("allowed = %v, blockers %v", p.Allowed, blockerCodes(p.Blockers))
			}
			if tc.want == "" {
				if len(p.Blockers) != 0 {
					t.Fatalf("unexpected blockers %v", blockerCodes(p.Blockers))
				}
				return
			}
			found := false
			for _, b := range p.Blockers {
				if b.Code == tc.want {
					found = true
					if tc.sqlst != "" && (b.SQLState == nil || *b.SQLState != tc.sqlst) {
						t.Errorf("blocker %s has the SQLSTATE %v, want %s", b.Code, b.SQLState, tc.sqlst)
					}
					if b.Reason == "" || b.Remedy == "" || b.Objects == nil {
						t.Errorf("blocker %+v lacks a reason, a remedy or its objects", b)
					}
				}
			}
			if !found {
				t.Fatalf("blockers %v lack %s", blockerCodes(p.Blockers), tc.want)
			}
		})
	}
}

func TestPlanOfARefusedExtensionHasNoOtherBlocker(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.down["b"] = true
	p := plan(t, c, "fx_refused", "on")
	if blockerCodes(p.Blockers) != blkRefused || len(p.LocksApplied) != 0 || p.RestartPlan != nil {
		t.Fatalf("plan %+v", p)
	}
}

func TestPlanFeatureInUseNamesTheObjects(t *testing.T) {
	c := newExtCluster(t, "a")
	var objs []string
	for i := 0; i < 30; i++ {
		objs = append(objs, "t"+string(rune('a'+i%26)))
	}
	c.cp.features["sharding"] = featureUse{Known: true, Count: 30, Objects: objs}
	p := plan(t, c, "fx_free", "on")
	b := p.Blockers[0]
	if b.Code != blkFeatureInUse || b.Count != 20 || len(b.Objects) != 20 || !strings.Contains(b.Reason, "30") || !strings.Contains(b.Remedy, "Undistribute") {
		t.Fatalf("blocker %+v", b)
	}
	found := false
	for _, ch := range p.Checks {
		if ch.Name == "features" && ch.State == "failed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("checks %+v", p.Checks)
	}
}

func TestPlanLocksAppliedAndFeaturesUnknown(t *testing.T) {
	c := newExtCluster(t, "a")
	p := plan(t, c, "fx_locker", "on")
	if len(p.LocksApplied) != 1 || p.LocksApplied[0] != "columnar" {
		t.Fatalf("locks %v", p.LocksApplied)
	}
	if off := plan(t, c, "fx_locker", "off"); len(off.LocksApplied) != 0 {
		t.Fatalf("an off plan applies no lock: %v", off.LocksApplied)
	}
	c.cp.featErr = errors.New("catalog unreadable")
	q := plan(t, c, "fx_free", "on")
	for _, ch := range q.Checks {
		if ch.Name == "features" && ch.State != "notChecked" {
			t.Fatalf("features check %+v", ch)
		}
	}
}

func TestPlanOfAPreloadExtensionHasARestartPlan(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.states["a"].Preload = []string{"kingres_shard"}
	p := plan(t, c, "fx_preload", "on")
	if p.Allowed || p.RestartPlan == nil || p.RestartPlan.Direction != "add" || len(p.RestartPlan.Steps) != 4 {
		t.Fatalf("plan %+v", p)
	}
	// Standbys first (instances 10 and 11), the map group last in its phase.
	if p.RestartPlan.Steps[0].Role != "standby" || p.RestartPlan.Steps[3].Role != "primary" {
		t.Fatalf("steps %+v", p.RestartPlan.Steps)
	}
	if q := plan(t, c, "fx_pure", "on"); q.RestartPlan != nil {
		t.Fatal("an extension without a library has no restart plan")
	}
}

func TestPlanRejectsBadRequests(t *testing.T) {
	c := newExtCluster(t, "a")
	_, err := c.leader().PlanSwitch(context.Background(), "shop", "fx_pure", api.ExtensionSwitchPlanRequest{State: "maybe"})
	wantCode(t, err, problem.ValidationFailed)
	_, err = c.leader().PlanSwitch(context.Background(), "nodb", "fx_pure", api.ExtensionSwitchPlanRequest{State: "on"})
	if err == nil {
		t.Fatal("an unknown database was accepted")
	}
	_, err = c.leader().PlanSwitch(context.Background(), "shop", "Bad;Name", api.ExtensionSwitchPlanRequest{State: "on"})
	wantCode(t, err, problem.NotFound)
}

func TestCatalogueSwitchesAndDigestStates(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = dBad
	c.install("fx_pure", "1.0")
	c.cp.deps["fx_pure"] = []api.ExtensionDependent{{Kind: "index", Name: "i"}}
	cat, err := c.leader().GetDatabaseExtensionCatalogue(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]api.DatabaseExtensionCatalogueEntry{}
	for _, e := range cat.Items {
		by[e.Name] = e
	}
	if len(cat.Items) != len(c.leader().registry().Entries()) || cat.Revision == "" || cat.DatabaseName != "shop" {
		t.Fatalf("catalogue %+v", cat)
	}
	if e := by["fx_pure"]; e.Description != "A pure fixture: types and functions only." || len(e.ExtensionConflicts) != 1 || e.ExtensionConflicts[0].Name != "fx_files" {
		t.Errorf("the catalogue of a database carries the description and the conflicts: %+v", e)
	}
	if e := by["fx_free"]; e.ExtensionConflicts == nil {
		t.Error("the conflicts of a catalogue entry are an empty list, never null")
	}
	if e := by["fx_files"]; e.DigestState != "mismatch" || e.Switch.CanTurnOn || blockerCodes(e.Switch.Blockers) != blkFilesDiffer || !e.Bundled {
		t.Errorf("fx_files %+v", e)
	} else {
		states := map[string]string{}
		for _, s := range e.Servers {
			states[s.ServerID] = s.DigestState
		}
		if states["a"] != "match" || states["b"] != "mismatch" {
			t.Errorf("servers %v", states)
		}
		for _, s := range e.Servers {
			if s.ServerID == "a" && (s.PackageMatches == nil || !*s.PackageMatches) {
				t.Error("a matches")
			}
			if s.ServerID == "b" && (s.PackageMatches == nil || *s.PackageMatches) {
				t.Error("b does not match")
			}
		}
	}
	if e := by["fx_refused"]; e.Switch.CanTurnOn || e.Switch.CanTurnOff || e.Compatibility.Colour != "red" || e.DigestState != "notApplicable" || e.Reason == nil || *e.Reason != "Duplicates KingresDB sharding." || e.SQLState == nil || *e.SQLState != "KE002" || e.Overlaps == nil || *e.Overlaps != "sharding" || len(e.PreloadLibraries) != 0 || e.Switch.Blockers[0].Code != blkRefused {
		t.Errorf("a refused entry is visible and never switchable: %+v", e)
	}
	if e := by["fx_unbundled"]; e.Bundled || e.Switch.CanTurnOn || blockerCodes(e.Switch.Blockers) != blkNotBundled {
		t.Errorf("fx_unbundled %+v", e)
	}
	if e := by["fx_pure"]; !e.Installed || e.Version == nil || *e.Version != "1.0" || e.Switch.CanTurnOn || e.Switch.CanTurnOff || blockerCodes(e.Switch.Blockers) != blkDependents {
		t.Errorf("fx_pure with a dependent %+v", e)
	}
	if e := by["fx_preload"]; len(e.PreloadLibraries) != 1 || e.PreloadLibraries[0] != "fxlib" || e.Reason != nil {
		t.Errorf("fx_preload names its library and has no reason: %+v", e)
	}
	if e := by["fx_second"]; !e.Switch.CanTurnOn || e.Scope != "database" || e.TargetVersion == nil {
		t.Errorf("fx_second %+v", e)
	}
	c.cp.deps["fx_pure"] = nil
	cat, _ = c.leader().GetDatabaseExtensionCatalogue(context.Background(), "shop")
	for _, e := range cat.Items {
		if e.Name == "fx_pure" && (!e.Switch.CanTurnOff || e.Switch.CanTurnOn) {
			t.Errorf("fx_pure without dependents %+v", e)
		}
	}
}

// The worst digest state of the servers is the one of the entry: a missing file is worse than another digest, which is worse than a match.
func TestCatalogueDigestStateIsTheWorstOfTheServers(t *testing.T) {
	c := newExtCluster(t, "a", "b", "c")
	state := func() string {
		cat, err := c.leader().GetDatabaseExtensionCatalogue(context.Background(), "shop")
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range cat.Items {
			if e.Name == "fx_files" {
				return e.DigestState
			}
		}
		t.Fatal("no fx_files")
		return ""
	}
	if s := state(); s != "match" {
		t.Fatalf("all match: %s", s)
	}
	c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = dBad
	if s := state(); s != "mismatch" {
		t.Fatalf("one differs: %s", s)
	}
	c.cp.states["c"].Digests["$extdir/fx_files/fx_files.control"] = ""
	if s := state(); s != "missing" {
		t.Fatalf("one file is missing and another differs: %s", s)
	}
	c.cp.states["c"].Digests["$extdir/fx_files/fx_files.control"] = dGood
	c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = dGood
	c.cp.states["c"].Digests["$extdir/fx_files/fx_files.so"] = ""
	if s := state(); s != "missing" {
		t.Fatalf("one file is missing, the others match: %s", s)
	}
	// A server that cannot be read is unknown, which is worse than a match.
	c.cp.states["c"].Digests["$extdir/fx_files/fx_files.so"] = dGood
	c.cp.down["c"] = true
	if s := state(); s != "unknown" {
		t.Fatalf("one server is down: %s", s)
	}
}

func TestCatalogueWithAServerDown(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.down["b"] = true
	cat, err := c.leader().GetDatabaseExtensionCatalogue(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	if !cat.Partial || len(cat.MissingServers) != 1 || cat.MissingServers[0].ServerID != "b" || cat.MissingServers[0].Reason != "unreachable" {
		t.Fatalf("partial %v %v", cat.Partial, cat.MissingServers)
	}
	for _, e := range cat.Items {
		if e.Status != "refused" && e.Switch.CanTurnOn {
			t.Errorf("%s can be turned on with a server missing", e.Name)
		}
		for _, s := range e.Servers {
			if s.ServerID == "b" && s.DigestState != "unknown" {
				t.Errorf("%s: server b has digest state %s", e.Name, s.DigestState)
			}
		}
	}
}

func TestListDatabaseExtensions(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.install("fx_pure", "1.0")
	c.cp.states["a"].Installed["fx_files"] = extInstalled{Version: "1.0", Schema: "public"}
	c.cp.states["b"].Installed["fx_files"] = extInstalled{Version: "9.9", Schema: "public"}
	c.install("stranger", "3.1")
	c.install("fx_second", "0.5")
	out, err := c.leader().ListDatabaseExtensions(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]api.DatabaseExtension{}
	for _, e := range out.Items {
		by[e.Name] = e
	}
	if e := by["fx_pure"]; e.State != "managed" || e.Version == nil || *e.Version != "1.0" || e.UpdateAvailable || e.TargetVersion == nil || len(e.Nodes) != 2 {
		t.Errorf("fx_pure %+v", e)
	}
	if e := by["fx_files"]; e.State != "partial" || e.Version != nil {
		t.Errorf("fx_files %+v", e)
	}
	if e := by["stranger"]; e.State != "unmanaged" || e.TargetVersion != nil {
		t.Errorf("stranger %+v", e)
	}
	if e := by["fx_second"]; !e.UpdateAvailable || e.State != "managed" {
		t.Errorf("fx_second at 0.5 can be updated to 1.0: %+v", e)
	}
	if e := by["kingres_shard"]; e.State != "managed" || e.TargetVersion != nil {
		t.Errorf("the extension of KingresDB is managed and has no target: %+v", e)
	}
	// The same version in another schema is partial too.
	c3 := newExtCluster(t, "a", "b")
	c3.cp.states["a"].Installed["fx_pure"] = extInstalled{Version: "1.0", Schema: "public"}
	c3.cp.states["b"].Installed["fx_pure"] = extInstalled{Version: "1.0", Schema: "ext"}
	out, _ = c3.leader().ListDatabaseExtensions(context.Background(), "shop")
	for _, e := range out.Items {
		if e.Name == "fx_pure" && (e.State != "partial" || e.Schema != nil || e.Version == nil) {
			t.Errorf("the same version in two schemas: %+v", e)
		}
	}
	// A server that lacks an extension the other has: partial.
	c2 := newExtCluster(t, "a", "b")
	c2.cp.states["a"].Installed["fx_pure"] = extInstalled{Version: "1.0", Schema: "public"}
	out, _ = c2.leader().ListDatabaseExtensions(context.Background(), "shop")
	for _, e := range out.Items {
		if e.Name == "fx_pure" && e.State != "partial" {
			t.Errorf("an extension that one server lacks is partial: %+v", e)
		}
	}
}

func TestExtensionPackages(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = ""
	out := c.leader().GetExtensionPackages(context.Background())
	if len(out.Items) != 2 || out.Partial {
		t.Fatalf("packages %+v", out)
	}
	find := func(server, ext string) api.ExtensionPackageFiles {
		for _, s := range out.Items {
			if s.ServerID == server {
				for _, e := range s.Extensions {
					if e.Name == ext {
						return e
					}
				}
			}
		}
		t.Fatalf("no %s on %s", ext, server)
		return api.ExtensionPackageFiles{}
	}
	if f := find("a", "fx_files"); f.Matches == nil || !*f.Matches || f.LibraryDigest == nil || *f.LibraryDigest != dGood || f.LibraryPresent == nil || !*f.LibraryPresent || f.DigestState != "match" {
		t.Errorf("a: %+v", f)
	}
	if f := find("b", "fx_files"); f.Matches == nil || *f.Matches || f.LibraryPresent == nil || *f.LibraryPresent || f.DigestState != "missing" || f.LibraryDigest != nil {
		t.Errorf("b lacks a file: %+v", f)
	}
	if f := find("a", "fx_pure"); f.Matches != nil || f.Version == nil || f.LibraryPresent != nil || f.DigestState != "notApplicable" {
		t.Errorf("a contrib entry has no digest to match: %+v", f)
	}
	for _, s := range out.Items {
		for _, e := range s.Extensions {
			if e.Name == "fx_refused" {
				t.Error("a refused entry has no files")
			}
		}
	}
	c.cp.down["b"] = true
	out = c.leader().GetExtensionPackages(context.Background())
	if !out.Partial || len(out.Items) != 1 || out.MissingServers[0].ServerID != "b" {
		t.Fatalf("with b down: %+v", out)
	}
}

func TestFeatureSetFromTheCatalogues(t *testing.T) {
	c := newExtCluster(t, "a")
	c.cp.features["sharding"] = featureUse{Known: true, Count: 2, Objects: []string{"public.orders", "schema tenant"}}
	c.cp.features["ledger"] = featureUse{Known: false}
	c.install("fx_locker", "1.0")
	fs, err := c.leader().GetDatabaseFeatureSet(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	if fs.Source != "catalogues" || len(fs.Features) != len(extregistry.Features) {
		t.Fatalf("feature set %+v", fs)
	}
	by := map[string]api.FeatureState{}
	for _, f := range fs.Features {
		by[f.Feature] = f
	}
	if f := by["sharding"]; f.State != "inUse" || f.InUseCount == nil || *f.InUseCount != 2 || len(f.InUseObjects) != 2 || f.Basis != "catalogues" || !f.Known {
		t.Errorf("sharding %+v", f)
	}
	if f := by["moves"]; f.State != "free" || f.InUseCount == nil || *f.InUseCount != 0 {
		t.Errorf("moves %+v", f)
	}
	// One object is in use.
	c.cp.features["moves"] = featureUse{Known: true, Count: 1, Objects: []string{"colocation 1 bucket 7"}}
	fs, _ = c.leader().GetDatabaseFeatureSet(context.Background(), "shop")
	for _, f := range fs.Features {
		if f.Feature == "moves" && (f.State != "inUse" || *f.InUseCount != 1) {
			t.Errorf("one object in use: %+v", f)
		}
	}
	c.cp.features["moves"] = featureUse{Known: true}
	if f := by["ledger"]; f.Known || f.Basis != "notAvailable" || f.InUseCount != nil || f.State != "unknown" {
		t.Errorf("ledger cannot be read yet: %+v", f)
	}
	if f := by["columnar"]; f.State != "locked" || f.LockedBy == nil || *f.LockedBy != "fx_locker" || f.LockReason == nil || *f.LockReason != "owns the columnar tables" {
		t.Errorf("columnar %+v", f)
	}
	c.cp.featErr = errors.New("unreadable")
	fs, _ = c.leader().GetDatabaseFeatureSet(context.Background(), "shop")
	for _, f := range fs.Features {
		if f.Feature != "columnar" && (f.Known || f.Basis != "notAvailable") {
			t.Errorf("with the catalogues unreadable %s is %+v", f.Feature, f)
		}
	}
}

func TestClusterUnsupported(t *testing.T) {
	o := &Ops{}
	if on, why := o.ClusterUnsupported(); on || len(why) != 0 || why == nil {
		t.Fatalf("off: %v %v", on, why)
	}
	o.ExtAllowUnlisted = true
	if on, why := o.ClusterUnsupported(); !on || len(why) != 1 || !strings.Contains(why[0], "extensions-allow-unlisted") {
		t.Fatalf("on: %v %v", on, why)
	}
}

// A server of a platform for which the registry has no set of digests (an RPM before its build has added the set) fails closed: the files are "missing", never a match; a
// server that does not say its platform is the default one.
func TestAServerOfAnotherPlatformFailsClosed(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.states["b"].Platform = "el9"
	cat, err := c.leader().GetDatabaseExtensionCatalogue(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range cat.Items {
		if e.Name != "fx_files" {
			continue
		}
		states := map[string]string{}
		for _, s := range e.Servers {
			states[s.ServerID] = s.DigestState
		}
		if states["a"] != "match" || states["b"] != "missing" || e.Switch.CanTurnOn {
			t.Errorf("fx_files on a server of a platform without digests: %v %+v", states, e.Switch)
		}
	}
	if (extServerState{}).platform() != extregistry.DefaultPlatform {
		t.Error("a server that says no platform is the default platform")
	}
}
