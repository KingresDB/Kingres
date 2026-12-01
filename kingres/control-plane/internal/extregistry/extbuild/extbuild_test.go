// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

const extRoot = "../../../../extensions"

func goodSource() SourceFile {
	return SourceFile{
		Name: "demo", License: "PostgreSQL", Homepage: "https://github.com/example/demo",
		Sources: []Source{{
			Majors: []int{18, 19}, Version: "1.2.3", ControlVersion: "1.2",
			URL:    "https://github.com/example/demo/archive/refs/tags/v1.2.3.tar.gz",
			SHA256: strings.Repeat("ab", 32), Commit: strings.Repeat("cd", 20), Strip: 1,
			Signature: "none: upstream publishes no signature for its releases",
		}},
	}
}

func goodRecipe() Recipe {
	return Recipe{
		Name: "demo", Extension: "demo", Build: "pgxs", Libraries: []string{"demo"},
		Files:           []string{"demo.control", "demo--${CONTROL_VERSION}.sql"},
		Omit:            []Omit{{Pattern: "demo--*--*.sql", Reason: "update scripts of earlier versions"}},
		NeededLibraries: []string{"libc.so.6"}, LicenseFiles: []string{"LICENSE"},
		Tests: Test{Installcheck: true}, Matrix: "ext-demo",
	}
}

func TestTheRecipesOfTheRepositoryAreValid(t *testing.T) {
	ents, err := os.ReadDir(extRoot)
	if os.IsNotExist(err) {
		t.Skip("the registry files of kingres/extensions are not beside a test binary that runs outside the source tree")
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(extRoot, e.Name(), "source.yaml")); err != nil {
			continue // a contrib extension: its recipe says source: contrib
		}
		n++
		s, r, err := LoadDir(filepath.Join(extRoot, e.Name()))
		if err != nil {
			t.Errorf("%s: %v", e.Name(), err)
			continue
		}
		for _, x := range s.Sources {
			for _, m := range x.Majors {
				v, err := Vars(s, r, m)
				if err != nil || !strings.Contains(v, "X_NAME='"+r.Name+"'") {
					t.Errorf("%s major %d: %v", e.Name(), m, err)
				}
			}
		}
	}
	if n < 3 {
		t.Errorf("only %d recipes with a source were found; pgvector, pg_cron and pgaudit are expected", n)
	}
}

// The registry and the recipes say the same: every bundled entry that is not contrib has a folder, its versions are the versions of the control file of the
// pinned source, and the files that the registry lists for a major are exactly the files that the recipe ships.
func TestTheRegistryAgreesWithTheRecipes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(extRoot, "extensions.yaml"))
	if os.IsNotExist(err) {
		t.Skip("the registry files of kingres/extensions are not beside a test binary that runs outside the source tree")
	}
	if err != nil {
		t.Fatal(err)
	}
	var f extregistry.File
	if err := yaml.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	folders := map[string]bool{}
	for _, e := range f.Entries {
		if !e.Bundled || e.Contrib {
			continue
		}
		var s SourceFile
		var r Recipe
		found := false
		ents, _ := os.ReadDir(extRoot)
		for _, d := range ents {
			if !d.IsDir() {
				continue
			}
			ss, rr, err := LoadDir(filepath.Join(extRoot, d.Name()))
			if err == nil && rr.Extension == e.Name {
				s, r, found = ss, rr, true
				folders[d.Name()] = true
			}
		}
		if !found {
			t.Errorf("%s: a bundled entry has no recipe folder", e.Name)
			continue
		}
		if s.License == "" {
			t.Errorf("%s: no licence", e.Name)
		}
		for _, v := range e.Versions {
			src, ok := s.For(v.Major)
			if !ok {
				t.Errorf("%s: the registry lists major %d, the recipe has no source for it", e.Name, v.Major)
				continue
			}
			if v.Default != src.ControlVersion {
				t.Errorf("%s major %d: the registry default %q is not the control version %q of the pinned source", e.Name, v.Major, v.Default, src.ControlVersion)
			}
			if !e.HasVersion(v.Major, src.ControlVersion) {
				t.Errorf("%s major %d: the version %q of the pinned source is not listed", e.Name, v.Major, src.ControlVersion)
			}
			// the files of the registry are the files of the recipe
			listed := map[string]bool{}
			for _, fl := range e.FilesFor(v.Major) {
				base := path.Base(fl.Path)
				if want := extregistry.ExtdirPrefix + r.Name + "/" + base; fl.Path != want {
					t.Errorf("%s: path %s must be %s", e.Name, fl.Path, want)
				}
				listed[base] = true
				ok := false
				for _, p := range r.Files {
					if m, _ := path.Match(Expand(p, src), base); m {
						ok = true
					}
				}
				for _, l := range r.Libraries {
					ok = ok || base == l+".so"
				}
				if !ok {
					t.Errorf("%s major %d: the registry lists %s, which the recipe does not ship", e.Name, v.Major, base)
				}
			}
			for _, p := range r.Files {
				p = Expand(p, src)
				if strings.ContainsAny(p, "*?") {
					continue
				}
				if !listed[p] {
					t.Errorf("%s major %d: the recipe ships %s and the registry does not list it", e.Name, v.Major, p)
				}
			}
			for _, l := range r.Libraries {
				if !listed[l+".so"] {
					t.Errorf("%s major %d: the library %s.so is not listed", e.Name, v.Major, l)
				}
			}
		}
	}
	ents, _ := os.ReadDir(extRoot)
	for _, d := range ents {
		if _, err := os.Stat(filepath.Join(extRoot, d.Name(), "source.yaml")); err == nil && !folders[d.Name()] {
			t.Errorf("the folder %s has a recipe and no bundled entry in the registry", d.Name())
		}
	}
}

func TestTheSourceFileRefusesWhatItMustRefuse(t *testing.T) {
	if err := goodSource().Validate(); err != nil {
		t.Fatalf("a good source file was refused: %v", err)
	}
	cases := map[string]func(*SourceFile){
		"no licence":             func(s *SourceFile) { s.License = "" },
		"copyleft licence":       func(s *SourceFile) { s.License = "GPL-2.0-or-later" },
		"source-available":       func(s *SourceFile) { s.License = "SSPL-1.0" },
		"http":                   func(s *SourceFile) { s.Sources[0].URL = "http://github.com/example/demo/archive/v1.2.3.tar.gz" },
		"a host that is not one": func(s *SourceFile) { s.Sources[0].URL = "https://example.org/demo-1.2.3.tar.gz" },
		"a query":                func(s *SourceFile) { s.Sources[0].URL += "?x=1" },
		"a branch, no version": func(s *SourceFile) {
			s.Sources[0].URL = "https://github.com/example/demo/archive/refs/heads/main.tar.gz"
		},
		"a short digest":       func(s *SourceFile) { s.Sources[0].SHA256 = "abcd" },
		"an upper-case digest": func(s *SourceFile) { s.Sources[0].SHA256 = strings.Repeat("AB", 32) },
		"no commit":            func(s *SourceFile) { s.Sources[0].Commit = "" },
		"a floating version":   func(s *SourceFile) { s.Sources[0].Version = "latest" },
		"no signature word":    func(s *SourceFile) { s.Sources[0].Signature = "" },
		"a major twice":        func(s *SourceFile) { s.Sources = append(s.Sources, s.Sources[0]) },
		"major 17":             func(s *SourceFile) { s.Sources[0].Majors = []int{17} },
		"a name with a slash":  func(s *SourceFile) { s.Name = "a/b" },
	}
	for name, mut := range cases {
		s := goodSource()
		s.Sources = append([]Source(nil), s.Sources...)
		mut(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: the source file was accepted", name)
		}
	}
}

func TestTheRecipeRefusesWhatItMustRefuse(t *testing.T) {
	if err := goodRecipe().Validate(); err != nil {
		t.Fatalf("a good recipe was refused: %v", err)
	}
	cases := map[string]func(*Recipe){
		"a build system that is not pgxs":    func(r *Recipe) { r.Build = "cmake" },
		"no libraries":                       func(r *Recipe) { r.Libraries = nil },
		"no control file":                    func(r *Recipe) { r.Files = []string{"demo--1.0.sql"} },
		"a path in files":                    func(r *Recipe) { r.Files = append(r.Files, "../etc/passwd") },
		"a shell word in files":              func(r *Recipe) { r.Files = append(r.Files, "a;b") },
		"an omit without a reason":           func(r *Recipe) { r.Omit = []Omit{{Pattern: "x.h"}} },
		"no allowed libraries":               func(r *Recipe) { r.NeededLibraries = nil },
		"a needed library with a path":       func(r *Recipe) { r.NeededLibraries = []string{"/lib/libc.so.6"} },
		"no licence files":                   func(r *Recipe) { r.LicenseFiles = nil },
		"no tests":                           func(r *Recipe) { r.Tests.Installcheck = false },
		"a make variable with a quote":       func(r *Recipe) { r.MakeVars = map[string]string{"X": "a'b"} },
		"a make variable name in lower case": func(r *Recipe) { r.MakeVars = map[string]string{"x": "1"} },
		"a config line with a semicolon":     func(r *Recipe) { r.Tests.Config = []string{"a = b; c"} },
		"a skipped test without a reason":    func(r *Recipe) { r.Tests.Skip = []Skip{{Test: "hnsw"}} },
		"a bad matrix id":                    func(r *Recipe) { r.Matrix = "demo" },
		"a shell expansion in a variable":    func(r *Recipe) { r.MakeVars = map[string]string{"X": "${HOME}"} },
	}
	for name, mut := range cases {
		r := goodRecipe()
		mut(&r)
		if err := r.Validate(); err == nil {
			t.Errorf("%s: the recipe was accepted", name)
		}
	}
}

func TestVarsAreQuotedAndExpanded(t *testing.T) {
	r := goodRecipe()
	r.MakeVars = map[string]string{"OPTFLAGS": "", "B": "x y"}
	v, err := Vars(goodSource(), r, 18)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"X_VERSION='1.2.3'\n", "X_CONTROL_VERSION='1.2'\n", "X_MAKE_VARS=('B=x y' 'OPTFLAGS=')\n", "X_FILES=('demo.control' 'demo--1.2.sql')\n", "X_OMIT=('demo--*--*.sql')\n"} {
		if !strings.Contains(v, want) {
			t.Errorf("the variables lack %q:\n%s", want, v)
		}
	}
	if _, err := Vars(goodSource(), r, 17); err == nil {
		t.Error("a major without a source gave variables")
	}
	if shq("a'b") != `'a'\''b'` {
		t.Errorf("shq: %s", shq("a'b"))
	}
}

func archive(t *testing.T, commit string, entries ...tar.Header) (string, string) {
	t.Helper()
	var raw bytes.Buffer
	zw := gzip.NewWriter(&raw)
	tw := tar.NewWriter(zw)
	if commit != "" {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": commit}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range entries {
		h := entries[i]
		if h.Typeflag == tar.TypeReg {
			h.Size = 3
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			_, _ = tw.Write([]byte("abc"))
		}
	}
	_ = tw.Close()
	_ = zw.Close()
	p := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(p, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw.Bytes())
	return p, hex.EncodeToString(sum[:])
}

func TestCheckArchive(t *testing.T) {
	commit := strings.Repeat("ab", 20)
	reg := tar.Header{Typeflag: tar.TypeReg, Name: "demo-1/file.c", Mode: 0o644}
	good, sum := archive(t, commit, tar.Header{Typeflag: tar.TypeDir, Name: "demo-1/", Mode: 0o755}, reg)
	src := Source{SHA256: sum, Commit: commit}
	if err := CheckArchive(good, src); err != nil {
		t.Fatalf("a good archive was refused: %v", err)
	}
	if err := CheckArchive(good, Source{SHA256: strings.Repeat("0", 64), Commit: commit}); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("a wrong digest: %v", err)
	}
	if err := CheckArchive(good, Source{SHA256: sum, Commit: strings.Repeat("cd", 20)}); err == nil || !strings.Contains(err.Error(), "commit") {
		t.Errorf("a wrong commit: %v", err)
	}
	bad := map[string]tar.Header{
		"an absolute name":   {Typeflag: tar.TypeReg, Name: "/etc/cron.d/x", Mode: 0o644},
		"a parent directory": {Typeflag: tar.TypeReg, Name: "demo-1/../../x", Mode: 0o644},
		"a link out":         {Typeflag: tar.TypeSymlink, Name: "demo-1/l", Linkname: "../../etc/passwd"},
		"an absolute link":   {Typeflag: tar.TypeSymlink, Name: "demo-1/l", Linkname: "/etc/passwd"},
		"a hard link out":    {Typeflag: tar.TypeLink, Name: "demo-1/l", Linkname: "../x"},
		"a device":           {Typeflag: tar.TypeChar, Name: "demo-1/dev", Mode: 0o644},
		"a fifo":             {Typeflag: tar.TypeFifo, Name: "demo-1/f", Mode: 0o644},
	}
	for name, h := range bad {
		p, s := archive(t, commit, h)
		if err := CheckArchive(p, Source{SHA256: s, Commit: commit}); err == nil {
			t.Errorf("%s: the archive was accepted", name)
		}
	}
	// every link is refused, also one that stays in the tree by its name: "k -> ." and "M -> k/.." lead out of it when the archive is extracted in order
	for name, hs := range map[string][]tar.Header{
		"a link inside the tree":  {{Typeflag: tar.TypeSymlink, Name: "demo-1/l", Linkname: "file.c"}},
		"a link to the directory": {{Typeflag: tar.TypeSymlink, Name: "demo-1/k", Linkname: "."}},
		"a chain of links":        {{Typeflag: tar.TypeSymlink, Name: "demo-1/k", Linkname: "."}, {Typeflag: tar.TypeSymlink, Name: "demo-1/M", Linkname: "k/.."}},
		"a hard link inside":      {{Typeflag: tar.TypeLink, Name: "demo-1/h", Linkname: "demo-1/file.c"}},
	} {
		p, s := archive(t, commit, hs...)
		if err := CheckArchive(p, Source{SHA256: s, Commit: commit}); err == nil || !strings.Contains(err.Error(), "link") {
			t.Errorf("%s: %v", name, err)
		}
	}
	nocommit, s2 := archive(t, "", reg)
	if err := CheckArchive(nocommit, Source{SHA256: s2, Commit: commit}); err == nil {
		t.Error("an archive that does not say its commit was accepted")
	}
	notgz := filepath.Join(t.TempDir(), "x")
	_ = os.WriteFile(notgz, []byte("plain text"), 0o600)
	sum2 := sha256.Sum256([]byte("plain text"))
	if err := CheckArchive(notgz, Source{SHA256: hex.EncodeToString(sum2[:]), Commit: commit}); err == nil {
		t.Error("a file that is not an archive was accepted")
	}
}

func stageDir(t *testing.T, files map[string]string) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(d, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestListFilesAndTheSBOM(t *testing.T) {
	d := stageDir(t, map[string]string{"demo.control": "c", "demo--1.2.sql": "s", "demo.so": "so"})
	l, err := ListFiles(d, "demo", 18)
	if err != nil || len(l) != 3 {
		t.Fatalf("%v %v", l, err)
	}
	if l[0].Path != "$extdir/demo/demo--1.2.sql" || l[1].Path != "$extdir/demo/demo.control" || l[2].Path != "$extdir/demo/demo.so" {
		t.Errorf("not sorted by path: %v", l)
	}
	sum := sha256.Sum256([]byte("so"))
	if l[2].SHA256 != hex.EncodeToString(sum[:]) || !strings.Contains(l.YAML(), `{major: 18, path: "$extdir/demo/demo.so", sha256: "`+l[2].SHA256+`"}`) {
		t.Errorf("digest or line wrong: %v", l)
	}
	if err := os.Symlink("demo.so", filepath.Join(d, "link.so")); err == nil {
		if _, err := ListFiles(d, "demo", 18); err == nil {
			t.Error("a link in the folder was listed")
		}
	}
	in := SBOMInput{Stage: stageDir(t, map[string]string{"demo.control": "c"}), ABI: strings.Repeat("e", 64), Compiler: "gcc 13", PGVersion: "PostgreSQL 18.7", Needed: []string{"libm.so.6", "libc.so.6"}, Epoch: 5}
	a, err := SBOM(goodSource(), goodRecipe(), 18, in)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := SBOM(goodSource(), goodRecipe(), 18, in)
	if !bytes.Equal(a, b) {
		t.Error("the SBOM of the same inputs differs")
	}
	for _, want := range []string{`"specVersion": "1.5"`, `"id": "PostgreSQL"`, strings.Repeat("ab", 32), `"kingres:abi-digest"`, `system-library:libc.so.6`, `"1970-01-01T00:00:05Z"`, "commit " + strings.Repeat("cd", 20)} {
		if !strings.Contains(string(a), want) {
			t.Errorf("the SBOM lacks %q", want)
		}
	}
	if strings.Contains(string(a), "kingres:unpinned") {
		t.Error("a pinned build says it is unpinned")
	}
	in.Unpinned = true
	u, _ := SBOM(goodSource(), goodRecipe(), 18, in)
	if !strings.Contains(string(u), `"kingres:unpinned"`) {
		t.Error("an unpinned build does not say so in its SBOM")
	}
	in.Unpinned = false
	in.Needed = []string{"libc.so.6"}
	c, _ := SBOM(goodSource(), goodRecipe(), 18, in)
	if bytes.Equal(a, c) {
		t.Error("another dependency list gave the same SBOM")
	}
}

const miniRegistry = `# header comment
revision: 1

entries:
  - name: plpgsql
    summary: The PL/pgSQL procedural language.
    status: supported
    bundled: true
    contrib: true
    testedVersion: "1.0"
    classes: [pureTypes]
    placement: everywhere
    versions: [{major: 18, versions: ["1.0"], default: "1.0"}]
  - name: demo
    summary: A demo.
    status: supported
    bundled: true
    testedVersion: "1.2"
    classes: [pureTypes]
    placement: everywhere
    versions: [{major: 18, versions: ["1.2"], default: "1.2"}]
    files:
      - {major: 18, path: "$extdir/demo/old.so", sha256: "0000000000000000000000000000000000000000000000000000000000000000"}

  # ---- refused
  - name: citus
    summary: Distributed PostgreSQL.
    status: refused
    classes: [refused]
    overlaps: sharding
    placement: everywhere
    reason: "Duplicates KingresDB sharding."
    sqlState: KE002
`

func TestWriteRegistryFilesChangesTheFilesOfOneEntryOnly(t *testing.T) {
	dir := t.TempDir()
	reg := filepath.Join(dir, "extensions.yaml")
	if err := os.WriteFile(reg, []byte(miniRegistry), 0o644); err != nil {
		t.Fatal(err)
	}
	d := stageDir(t, map[string]string{"demo.control": "c", "demo--1.2.sql": "s", "demo.so": "so"})
	l, _ := ListFiles(d, "demo", 18)
	df := filepath.Join(dir, "d18.yaml")
	if err := os.WriteFile(df, []byte(l.YAML()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteRegistryFiles(reg, "demo", []string{df}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(reg)
	text := string(got)
	if strings.Contains(text, "old.so") || !strings.Contains(text, "$extdir/demo/demo.so") {
		t.Errorf("the files were not replaced:\n%s", text)
	}
	// everything else is as it was: the comments, the refused entry, the blank line before the section comment
	old := "      - {major: 18, path: \"$extdir/demo/old.so\", sha256: \"0000000000000000000000000000000000000000000000000000000000000000\"}\n"
	rest := strings.Replace(miniRegistry, old, l.YAML(), 1)
	if text != rest {
		t.Errorf("more than the files changed:\n%s\n---\n%s", text, rest)
	}
	// a second run gives the same file
	if err := WriteRegistryFiles(reg, "demo", []string{df}); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(reg)
	if !bytes.Equal(got, again) {
		t.Error("a second run changed the file")
	}
	if err := WriteRegistryFiles(reg, "nothere", []string{df}); err == nil {
		t.Error("an entry that does not exist was written")
	}
	// a list that makes the registry invalid is refused and the file is untouched
	bad := filepath.Join(dir, "bad.yaml")
	_ = os.WriteFile(bad, []byte("      - {major: 18, path: \"$extdir/demo/x.so\", sha256: \"zz\"}\n"), 0o644)
	if err := WriteRegistryFiles(reg, "demo", []string{bad}); err == nil {
		t.Error("an invalid digest was accepted")
	}
	after, _ := os.ReadFile(reg)
	if !bytes.Equal(got, after) {
		t.Error("a refused change touched the file")
	}
	if err := WriteRegistryFiles(reg, "plpgsql", []string{df}); err == nil {
		t.Error("files of a contrib entry were accepted")
	}
}

func TestComparePins(t *testing.T) {
	a := ABIDigests{Profile: "release", Major: 18, Roots: map[string]string{}, Closure: "c1", Combined: "x1"}
	for _, r := range AbiRoots {
		a.Roots[r] = "d-" + r
	}
	if err := ComparePins(a, a.Text()); err != nil {
		t.Fatalf("the pinned text of itself: %v", err)
	}
	b := a
	b.Roots = map[string]string{}
	for k, v := range a.Roots {
		b.Roots[k] = v
	}
	b.Roots["PlannerInfo"] = "changed"
	if err := ComparePins(b, a.Text()); err == nil || !strings.Contains(err.Error(), "PlannerInfo") || strings.Contains(err.Error(), "Query") {
		t.Errorf("a changed root must be named, and only it: %v", err)
	}
	c := a
	c.Closure = "c2"
	if err := ComparePins(c, a.Text()); err == nil || !strings.Contains(err.Error(), "through pointers") {
		t.Errorf("a changed closure: %v", err)
	}
	if err := ComparePins(a, ""); err == nil {
		t.Error("an empty pin was accepted")
	}
}

// The probe is compiled against a real installation when the test is told which one (the developer installs of the project).
func TestTheABIDigestOfAnInstallation(t *testing.T) {
	pg := os.Getenv("KINGRES_TEST_PG_CONFIG")
	if pg == "" {
		t.Skip("KINGRES_TEST_PG_CONFIG names no pg_config")
	}
	a, err := ComputeABI(pg, "gcc")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ComputeABI(pg, "gcc")
	if err != nil || a.Combined != b.Combined {
		t.Fatalf("the digest is not stable: %v", err)
	}
	if len(a.Roots) != len(AbiRoots) || len(a.Combined) != 64 || len(a.Closure) != 64 {
		t.Errorf("%+v", a)
	}
	pins := os.Getenv("KINGRES_TEST_ABI_PINS")
	if pins != "" {
		var out bytes.Buffer
		if err := ABICommand(&out, pg, "gcc", pins); err != nil {
			t.Errorf("the installation differs from its pin: %v", err)
		}
	}
}

func TestAPrefixInAMakeVariableIsExpandedOnlyByTheBuild(t *testing.T) {
	r := goodRecipe()
	r.MakeVars = map[string]string{"PG_LDFLAGS": "-Wl,-rpath,${PREFIX}/lib"}
	if err := r.Validate(); err != nil {
		t.Fatalf("${PREFIX} was refused: %v", err)
	}
	v, err := Vars(goodSource(), r, 18)
	if err != nil || !strings.Contains(v, "X_MAKE_VARS=('PG_LDFLAGS=-Wl,-rpath,${PREFIX}/lib')") {
		t.Fatalf("%v\n%s", err, v)
	}
}

// The RPM build writes its own set (el9) beside the one of the Debian package and the image: writing the set of one platform leaves the others as they are.
func TestWriteRegistryFilesKeepsTheSetsOfOtherPlatforms(t *testing.T) {
	dir := t.TempDir()
	reg := filepath.Join(dir, "extensions.yaml")
	if err := os.WriteFile(reg, []byte(miniRegistry), 0o644); err != nil {
		t.Fatal(err)
	}
	d := stageDir(t, map[string]string{"demo.control": "c", "demo--1.2.sql": "s", "demo.so": "so"})
	write := func(platform, name string) {
		l, err := ListFiles(d, "demo", 18, platform)
		if err != nil {
			t.Fatal(err)
		}
		df := filepath.Join(dir, name)
		if err := os.WriteFile(df, []byte(l.YAML()), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := WriteRegistryFiles(reg, "demo", []string{df}); err != nil {
			t.Fatal(err)
		}
	}
	write(extregistry.DefaultPlatform, "d.yaml")
	if err := os.WriteFile(filepath.Join(d, "demo.so"), []byte("el9 build"), 0o644); err != nil {
		t.Fatal(err)
	}
	write("el9", "e.yaml")
	raw, _ := os.ReadFile(reg)
	var f extregistry.File
	if err := yaml.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	var e extregistry.Entry
	for _, x := range f.Entries {
		if x.Name == "demo" {
			e = x
		}
	}
	if len(e.FilesForPlatform(18, extregistry.DefaultPlatform)) != 3 || len(e.FilesForPlatform(18, "el9")) != 3 || len(e.Files) != 6 {
		t.Fatalf("both sets are there: %+v", e.Files)
	}
	def, el := e.FilesForPlatform(18, extregistry.DefaultPlatform), e.FilesForPlatform(18, "el9")
	if def[2].SHA256 == el[2].SHA256 || strings.Contains(string(raw), `platform: "ubuntu2404-amd64"`) {
		t.Errorf("the library differs by platform and the default platform is written as none: %s", raw)
	}
	// the default set again, from another build: the el9 set stays
	if err := os.WriteFile(filepath.Join(d, "demo.so"), []byte("so again"), 0o644); err != nil {
		t.Fatal(err)
	}
	write(extregistry.DefaultPlatform, "d2.yaml")
	raw, _ = os.ReadFile(reg)
	if strings.Count(string(raw), `platform: "el9"`) != 3 {
		t.Errorf("the el9 set was changed:\n%s", raw)
	}
}
