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
	if len(supported) != 2 || !supported["plpgsql"] || !supported["pg_stat_statements"] {
		t.Errorf("the entries that are not refused must be plpgsql and pg_stat_statements until the owner approves a list: %v", supported)
	}
	wantRefused := map[string]string{"citus": "sharding", "citus_columnar": "columnar", "timescaledb": "timePartitioning", "pg_partman": "timePartitioning", "pg_mooncake": "columnar", "pglogical": "failover"}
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
		t.Errorf("libraries %v", libs)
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
