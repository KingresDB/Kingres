// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"os"
	"strings"
	"testing"
)

// The registry that kingresd embeds is valid, is the one the file says, and follows the policy of the project owner: until the owner approves a list it
// holds the entries of the first release and the refused ones, and nothing else. The behaviour of the registry is tested with fixtures (the other test
// files), never with a curated list.
func TestEmbeddedRegistry(t *testing.T) {
	r := Default()
	if r.Revision() != GeneratedRevision {
		t.Fatalf("revision %s differs from the generated constant %s: run go generate", r.Revision(), GeneratedRevision)
	}
	supported, refused := map[string]bool{}, map[string]string{}
	for _, e := range r.Entries() {
		switch e.Status {
		case StatusRefused:
			refused[e.Name] = e.Overlaps
		default:
			supported[e.Name] = true
		}
	}
	// The entries that are not refused: the two of the first release and the contrib set that the owner approved on 2026-11-28. Nothing else is listed until the
	// owner approves it: the files that are not contrib come with the packaging of the third-party extensions.
	wantSupported := []string{"plpgsql", "pg_stat_statements", "pgcrypto", "uuid-ossp", "citext", "hstore", "pg_trgm", "btree_gin", "btree_gist", "fuzzystrmatch", "unaccent",
		"intarray", "ltree", "cube", "earthdistance", "isn", "seg", "tablefunc", "bloom", "lo", "tsm_system_rows", "tsm_system_time", "dict_int",
		"amcheck", "pgstattuple", "pg_buffercache", "pg_visibility", "pg_prewarm"}
	if len(supported) != len(wantSupported) {
		t.Errorf("the entries that are not refused are the approved ones and no other: %v", supported)
	}
	for _, n := range wantSupported {
		if !supported[n] {
			t.Errorf("%s is approved and is not listed", n)
		}
	}
	// Not listed on purpose (the owner did not approve them): KE001 for each of them.
	for _, n := range []string{"file_fdw", "adminpack", "pageinspect", "pg_surgery", "refint", "autoinc", "insert_username", "moddatetime", "tcn"} {
		if _, ok := r.Lookup(n); ok {
			t.Errorf("%s must not be in the registry", n)
		}
	}
	wantRefused := map[string]string{"citus": "sharding", "citus_columnar": "columnar", "timescaledb": "timePartitioning", "pg_partman": "timePartitioning", "pg_mooncake": "columnar", "pglogical": "failover",
		"postgres_fdw": "sharding", "dblink": "sharding", "pg_repack": "ledger", "pg_ivm": "ledger"}
	for name, comp := range wantRefused {
		if refused[name] != comp {
			t.Errorf("%s must be refused for overlapping %s, has %q", name, comp, refused[name])
		}
	}
	for _, e := range r.Entries() {
		if e.Status == StatusRefused {
			if e.Colour() != ColourRed || e.Installable() || e.Bundled || len(e.Versions) > 0 || len(e.Preload) > 0 || e.Classes[0] != "refused" {
				t.Errorf("%s: a refused entry is red, not installable, not bundled and has no versions or library", e.Name)
			}
		}
	}
	// The first release: bundled contrib entries with a tested version; pg_stat_statements needs its library and is per node.
	for _, name := range []string{"plpgsql", "pg_stat_statements"} {
		if e, _ := r.Lookup(name); !e.Bundled || !e.Contrib || e.TestedVersion == "" || !e.IsVerified() {
			t.Errorf("%s is a bundled contrib extension with a tested version", name)
		}
	}
	if e, _ := r.Lookup("pg_stat_statements"); !e.NeedsPreload || e.Placement != PlacementPerNode || e.PreloadRank != 10 {
		t.Error("pg_stat_statements needs its library and is per node")
	}
	if libs := r.PreloadLibraries(); len(libs) != 1 || libs[0] != "pg_stat_statements" {
		t.Errorf("libraries %v: the contrib set needs no preload", libs)
	}
	// The contrib set: bundled, no files, every node for types and index methods, one node for the administration tools, never a preload.
	perNode := map[string]bool{"lo": true, "amcheck": true, "pgstattuple": true, "pg_buffercache": true, "pg_visibility": true, "pg_prewarm": true}
	for _, n := range wantSupported[2:] {
		e, _ := r.Lookup(n)
		if !e.Bundled || !e.Contrib || len(e.Files) > 0 || e.NeedsPreload || len(e.Preload) > 0 || len(e.Locks) > 0 || len(e.NeedsFree) > 0 {
			t.Errorf("%s: a contrib entry is bundled, has no files, no preload and no lock: %+v", n, e)
		}
		if perNode[n] != (e.Placement == PlacementPerNode) {
			t.Errorf("%s: placement %s", n, e.Placement)
		}
	}
	if e, _ := r.Lookup("earthdistance"); len(e.Requires) != 1 || e.Requires[0] != "cube" {
		t.Error("earthdistance needs cube")
	}
}

// Every supported entry has a recipe next to the registry.
func TestEverySupportedEntryHasARecipe(t *testing.T) {
	if _, err := os.Stat("../../../extensions/extensions.yaml"); err != nil {
		t.Skip("the registry files of kingres/extensions are not beside a test binary that runs outside the source tree")
	}
	for _, e := range Default().Entries() {
		if e.Status == StatusRefused {
			if _, err := os.Stat("../../../extensions/" + e.Name); err == nil {
				t.Errorf("%s is refused and has a recipe", e.Name)
			}
			continue
		}
		if e.Contrib {
			continue // a module of the PostgreSQL contrib tree: built by the server build, no recipe of its own
		}
		name := e.Name
		b, err := os.ReadFile("../../../extensions/" + name + "/recipe.yaml")
		if err != nil {
			t.Errorf("%s has no recipe: %v", name, err)
			continue
		}
		if !strings.Contains(string(b), "name: "+name) {
			t.Errorf("the recipe of %s does not name it", name)
		}
	}
}
