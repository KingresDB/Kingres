// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"os"
	"strings"
	"testing"
)

// The registry that kingresd embeds is valid, is the one the file says, and follows the policy of the project owner: it holds the entries of the first
// release, two of the three extensions that the owner approved on 2026-11-25 (pgvector, pgaudit; pg_cron is withheld from 0.2.0) and the refused ones, and nothing else. The behaviour of
// the registry is tested with fixtures (the other test files), never with a curated list.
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
		"amcheck", "pgstattuple", "pg_buffercache", "pg_visibility", "pg_prewarm", "vector", "pgaudit"}
	contribSet := wantSupported[2 : len(wantSupported)-2]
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
		"postgres_fdw": "sharding", "dblink": "sharding", "pg_repack": "ledger", "pg_ivm": "ledger",
		"pg_cron": ""} // pg_cron is withheld from 0.2.0 (see below): it overlaps no component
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
	if libs := r.PreloadLibraries(); strings.Join(libs, ",") != "pg_stat_statements,pgaudit" {
		t.Errorf("libraries %v: the contrib set needs no preload", libs)
	}
	// The contrib set: bundled, no files, every node for types and index methods, one node for the administration tools, never a preload.
	perNode := map[string]bool{"lo": true, "amcheck": true, "pgstattuple": true, "pg_buffercache": true, "pg_visibility": true, "pg_prewarm": true}
	for _, n := range contribSet {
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
	// The two real extensions: bundled, not contrib, with files for both majors, and the placement and preload that the design gives them.
	for name, w := range map[string]struct {
		placement string
		preload   bool
	}{"vector": {PlacementEverywhere, false}, "pgaudit": {PlacementPerNode, true}} {
		e, ok := r.Lookup(name)
		if !ok || !e.Bundled || e.Contrib || e.Placement != w.placement || e.NeedsPreload != w.preload || !e.IsVerified() {
			t.Errorf("%s: %+v", name, e)
			continue
		}
		for _, m := range []int{18, 19} {
			v, ok := e.VersionsFor(m)
			if !ok || len(e.FilesFor(m)) < 3 || !e.HasVersion(m, v.Default) {
				t.Errorf("%s major %d: files or version missing", name, m)
			}
		}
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
		if e.Contrib {
			b, err := os.ReadFile("../../../extensions/" + name + "/recipe.yaml")
			if err != nil {
				t.Errorf("%s has no recipe: %v", name, err)
			} else if !strings.Contains(string(b), "name: "+name) {
				t.Errorf("the recipe of %s does not name it", name)
			}
			continue
		}
		// A bundled extension that is not contrib has a folder named after the upstream project, whose recipe.yaml says which extension it builds.
		found := false
		dirs, _ := os.ReadDir("../../../extensions")
		for _, d := range dirs {
			b, err := os.ReadFile("../../../extensions/" + d.Name() + "/recipe.yaml")
			if err == nil && strings.Contains(string(b), "\nextension: "+name+"\n") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s has no recipe", name)
		}
	}
}

// The files that the embedded registry lists for the bundled third-party extensions are what the checks of kingresd can use: every one is below its project's folder of
// $extdir, a file that differs or is missing is found, and a preload library has a library file in its folder (the preload check looks for "/<library>.so").
func TestTheBundledEntriesOfTheEmbeddedRegistryCanBeChecked(t *testing.T) {
	r := Default()
	n := 0
	for _, e := range r.Entries() {
		if !e.Bundled || e.Contrib {
			continue
		}
		n++
		for _, v := range e.Versions {
			files := e.FilesFor(v.Major)
			if len(files) == 0 {
				t.Errorf("%s major %d lists no file", e.Name, v.Major)
				continue
			}
			found := map[string]string{}
			var control bool
			for _, f := range files {
				rest := strings.TrimPrefix(f.Path, ExtdirPrefix)
				if parts := strings.Split(rest, "/"); len(parts) != 2 {
					t.Errorf("%s: %s must be <project>/<file> below $extdir", e.Name, f.Path)
				}
				found[f.Path] = f.SHA256
				control = control || strings.HasSuffix(f.Path, "/"+e.Name+".control")
			}
			if !control {
				t.Errorf("%s major %d: its control file is not listed", e.Name, v.Major)
			}
			if st, d := e.CheckFiles(v.Major, found); st != DigestMatch {
				t.Errorf("%s: the registry's own digests are %s: %s", e.Name, st, d)
			}
			for _, f := range files {
				bad := map[string]string{}
				for k, x := range found {
					bad[k] = x
				}
				bad[f.Path] = strings.Repeat("0", 64)
				if st, _ := e.CheckFiles(v.Major, bad); st != DigestMismatch {
					t.Errorf("%s: another digest of %s is %s", e.Name, f.Path, st)
				}
				delete(bad, f.Path)
				if st, _ := e.CheckFiles(v.Major, bad); st != DigestMissing {
					t.Errorf("%s: a missing %s is %s", e.Name, f.Path, st)
				}
			}
			for _, lib := range e.Preload {
				ok := false
				for _, f := range files {
					ok = ok || strings.HasSuffix(f.Path, "/"+lib+".so")
				}
				if !ok {
					t.Errorf("%s major %d: the preload library %s has no file %s.so in the registry", e.Name, v.Major, lib, lib)
				}
			}
		}
	}
	if n != 2 {
		t.Errorf("%d bundled third-party entries, want vector and pgaudit", n)
	}
}

func TestRequiredSettingsOfTheBundledEntries(t *testing.T) {
	r := Default()
	audit, _ := r.Lookup("pgaudit")
	if len(cron.Settings) != 3 || len(audit.Settings) != 1 || cron.WorkerSlots != 5 {
		t.Fatalf("settings of pg_cron %+v (slots %d), pgaudit %+v", cron.Settings, cron.WorkerSlots, audit.Settings)
	}
	bg, jobs, dbn, log := cron.Settings[0], cron.Settings[1], cron.Settings[2], audit.Settings[0]
	for _, c := range []struct {
		have string
		ok   bool
	}{
		{bg, "on", true}, {bg, "off", false}, {bg, "", false},
		{jobs, "4", true}, {jobs, "1", true}, {jobs, "32", false}, {jobs, "many", false},
		{dbn, "shop", true}, {dbn, "postgres", false}, {dbn, "", false}, {dbn, "template1", false}, {dbn, "kingres_system", false}, {dbn, "Shop", false}, {dbn, "a b", false}, {dbn, "x';drop", false},
		{log, "write, ddl", true}, {log, "none", false}, {log, "", false}, {log, "NONE", false}, {log, "READ", true}, {log, "all", true}, {log, "all, -read, -write, -function, -role, -ddl, -misc, -misc_set", false}, {log, "all, -misc", true}, {log, "none, write", true}, {log, "write, none", false}, {log, "-write", false}, {log, "write, -all", false}, {log, "write, -all, ddl", true}, {log, "all, -ALL", false}, {log, "bogus", false}, {log, " Ddl ,  role", true},
	} {
		if got := log.Holds(c.have); got != c.ok {
			t.Errorf("%s with %q: %v", log.Name, c.have, got)
		}
	}
	if jobs.Want() != "at most 4" || log.Want() != "a list that names at least one audit class" || bg.Want() != "= on" || dbn.Want() != "the name of a user database that has sharding on" {
		t.Errorf("%s %s %s", jobs.Want(), log.Want(), bg.Want())
	}
}

// pg_cron is withheld from release 0.2.0: it is a refused entry that names no overlap, has no version, file, library or setting, and says in its reason that it is not part of
// the release and is planned to return. It is not in the preload allowlist and cannot be installed.
func TestPgCronIsWithheldFromTheRelease(t *testing.T) {
	r := Default()
	e, ok := r.Lookup("pg_cron")
	if !ok {
		t.Fatal("pg_cron is not listed: a user would not find why it is missing")
	}
	if e.Status != StatusRefused || !e.Withheld || e.Overlaps != "" || e.Installable() || e.Bundled || len(e.Versions) > 0 || len(e.Files) > 0 || len(e.Preload) > 0 || len(e.Settings) > 0 || e.WorkerSlots != 0 {
		t.Errorf("pg_cron must be a withheld refused entry with nothing to ship: %+v", e)
	}
	for _, want := range []string{"Not part of 0.2.0", "cannot be switched on through the control plane yet", "planned for a later release"} {
		if !strings.Contains(e.Reason, want) {
			t.Errorf("the reason %q lacks %q", e.Reason, want)
		}
	}
	if _, ok := r.PreloadEntry("pg_cron"); ok {
		t.Error("pg_cron has a preload entry")
	}
	for _, l := range r.PreloadLibraries() {
		if l == "pg_cron" {
			t.Error("pg_cron is in the preload allowlist")
		}
	}
	// no other refused entry is withheld, and the rule needs a reason and no overlap
	for _, x := range r.Entries() {
		if x.Withheld && x.Name != "pg_cron" {
			t.Errorf("%s is withheld", x.Name)
		}
	}
	base := func() File {
		return File{Revision: 1, Entries: []Entry{{Name: "x", Summary: "s", Status: StatusRefused, Classes: []string{"refused"}, Placement: PlacementEverywhere, Reason: "r", SQLState: "KE002", Withheld: true}}}
	}
	if p := Validate(base()); len(p) != 0 {
		t.Fatalf("a withheld entry was refused: %v", p)
	}
	for name, mod := range map[string]func(*File){
		"with an overlap":      func(f *File) { f.Entries[0].Overlaps = "sharding" },
		"without a reason":     func(f *File) { f.Entries[0].Reason = "" },
		"on a supported entry": func(f *File) { f.Entries[0].Status = StatusSupported },
	} {
		g := base()
		mod(&g)
		if p := Validate(g); len(p) == 0 {
			t.Errorf("a withheld entry %s was accepted", name)
		}
	}
}

func TestARequiredSettingIsChecked(t *testing.T) {
	four := 4
	base := func() File {
		return File{Revision: 1, Entries: []Entry{{Name: "x", Summary: "s", Status: StatusSupported, Classes: []string{"preload"}, Placement: PlacementPerNode,
			Versions: []MajorVersions{{Major: 18, Versions: []string{"1"}, Default: "1"}}, Preload: []string{"x"}, PreloadRank: 1, NeedsPreload: true}}}
	}
	ok := base()
	ok.Entries[0].Settings = []RequiredSetting{{Name: "x.mode", Value: "on", Why: "it needs it"}}
	if p := Validate(ok); len(p) != 0 {
		t.Fatalf("%v", p)
	}
	for name, s := range map[string]RequiredSetting{
		"no name":                {Value: "on", Why: "w"},
		"no dot":                 {Name: "mode", Value: "on", Why: "w"},
		"two conditions":         {Name: "x.m", Value: "on", NotValue: "off", Why: "w"},
		"no condition":           {Name: "x.m", Why: "w"},
		"no reason":              {Name: "x.m", Value: "on"},
		"a value and max":        {Name: "x.m", Value: "on", AtMost: &four, Why: "w"},
		"a value and a database": {Name: "x.m", Value: "on", DatabaseName: true, Why: "w"},
	} {
		f := base()
		f.Entries[0].Settings = []RequiredSetting{s}
		if p := Validate(f); len(p) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A platform has its own digests: the default platform's files are what FilesFor returns, an RPM adds a second set for el9, and a platform that is not of the form os-arch is refused.
func TestDigestsPerPlatform(t *testing.T) {
	h := func(c string) string { return strings.Repeat(c, 64) }
	f := File{Revision: 1, Entries: []Entry{{Name: "x", Summary: "s", Status: StatusSupported, Classes: []string{"pureTypes"}, Placement: PlacementEverywhere, Bundled: true, TestedVersion: "1",
		Versions: []MajorVersions{{Major: 18, Versions: []string{"1"}, Default: "1"}},
		Files:    []BundledFile{{Major: 18, Path: "$extdir/x/x.so", SHA256: h("a")}, {Major: 18, Path: "$extdir/x/x.so", SHA256: h("b"), Platform: "el9"}}}}}
	if p := Validate(f); len(p) != 0 {
		t.Fatalf("%v", p)
	}
	e := f.Entries[0]
	if g := e.FilesFor(18); len(g) != 1 || g[0].SHA256 != h("a") {
		t.Errorf("default platform: %+v", g)
	}
	if g := e.FilesForPlatform(18, "el9"); len(g) != 1 || g[0].SHA256 != h("b") {
		t.Errorf("el9: %+v", g)
	}
	if st, _ := e.CheckFiles(18, map[string]string{"$extdir/x/x.so": h("b")}); st != DigestMismatch {
		t.Errorf("the digest of another platform is not a match: %s", st)
	}
	f.Entries[0].Files[1].Platform = "EL 9"
	if p := Validate(f); len(p) == 0 {
		t.Error("a platform that is not os-arch was accepted")
	}
	only := f
	only.Entries = []Entry{f.Entries[0]}
	only.Entries[0].Files = []BundledFile{{Major: 18, Path: "$extdir/x/x.so", SHA256: h("b"), Platform: "el9"}}
	if p := Validate(only); len(p) == 0 {
		t.Error("an entry with files for another platform only has none for the default platform and must be refused")
	}
}

// The index access methods of the bundled entries are listed for tables, so that a table that already has such an index can be distributed (the table rule of
// kingres_shard refuses an access method that the registry does not list), and the recall settings of pgvector are forwarded to the groups.
func TestAccessMethodsOfTheEntriesThatBringOne(t *testing.T) {
	r := Default()
	vec, _ := r.Lookup("vector")
	bloom, _ := r.Lookup("bloom")
	if strings.Join(vec.AccessMethods, ",") != "hnsw,ivfflat" || strings.Join(bloom.AccessMethods, ",") != "bloom" {
		t.Errorf("access methods: vector %v, bloom %v", vec.AccessMethods, bloom.AccessMethods)
	}
	for _, want := range []string{"hnsw.ef_search", "hnsw.iterative_scan", "ivfflat.probes", "ivfflat.iterative_scan"} {
		found := false
		for _, s := range vec.ForwardedSettings {
			found = found || s == want
		}
		if !found {
			t.Errorf("vector does not forward %s", want)
		}
	}
}

// BundledSetting is the whole of the opening of the configuration policy: a supported and bundled entry names the setting, and nothing else is found.
func TestBundledSettingIsTheRegistryNamesOnly(t *testing.T) {
	r := Default()
	for name, want := range map[string]string{"cron.use_background_workers": "pg_cron", "cron.max_running_jobs": "pg_cron", "cron.database_name": "pg_cron", "pgaudit.log": "pgaudit", "CRON.DATABASE_NAME": "pg_cron"} {
		if _, entry, ok := r.BundledSetting(name); !ok || entry != want {
			t.Errorf("%s: entry %q, found %v", name, entry, ok)
		}
	}
	for _, name := range []string{"cron.host", "cron.log_run", "archive_command", "ssl_cert_file", "cron", "cron.", "hnsw.ef_search", "pgaudit.log_catalog", "", "cron.database_name ", "cron.database_name;"} {
		if s, entry, ok := r.BundledSetting(name); ok {
			t.Errorf("%q is found (%+v of %s)", name, s, entry)
		}
	}
	// An entry that is not supported or not bundled opens nothing, and a name has one rule.
	four := 4
	mk := func(status string, bundled bool) *Registry {
		e := Entry{Name: "x", Summary: "s", Status: status, Bundled: bundled, Settings: []RequiredSetting{{Name: "x.n", AtMost: &four, Why: "w"}}}
		return &Registry{file: File{Revision: 1, Entries: []Entry{e}}}
	}
	for _, c := range []struct {
		status  string
		bundled bool
		want    bool
	}{{StatusSupported, true, true}, {StatusSupported, false, false}, {StatusLocalOnly, true, false}, {StatusRefused, true, false}} {
		if _, _, ok := mk(c.status, c.bundled).BundledSetting("x.n"); ok != c.want {
			t.Errorf("%s bundled=%v: %v", c.status, c.bundled, ok)
		}
	}
	dup := Default().file
	dup.Entries = append(append([]Entry(nil), dup.Entries...), Entry{Name: "other", Summary: "s", Status: StatusSupported, Classes: []string{"pureTypes"}, Placement: PlacementEverywhere,
		Versions: []MajorVersions{{Major: 18, Versions: []string{"1"}, Default: "1"}}, Settings: []RequiredSetting{{Name: "cron.database_name", DatabaseName: true, Why: "w"}}})
	found := false
	for _, p := range Validate(dup) {
		found = found || strings.Contains(p, "already listed by pg_cron")
	}
	if !found {
		t.Error("two entries may list one setting")
	}
}
