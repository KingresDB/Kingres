// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

const (
	yamlPath = "../../../../extensions/extensions.yaml"
	goPath   = "../registry_gen.go"
	cPath    = "../../../../../contrib/kingres_shard/src/ext_registry.h"
)

func read(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		t.Skip("the registry files of kingres/extensions are not beside a test binary that runs outside the source tree")
	}
	if err != nil {
		t.Fatal(err)
	}
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

// The two generated files are what the generator makes of the reviewed file: a change of extensions.yaml without go generate fails here.
func TestGeneratedFilesAreCurrent(t *testing.T) {
	f, err := Parse(read(t, yamlPath))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, goPath), GoSource(f)) {
		t.Error("registry_gen.go is stale; run: go generate ./internal/extregistry")
	}
	if !bytes.Equal(read(t, cPath), CHeader(f)) {
		t.Error("contrib/kingres_shard/src/ext_registry.h is stale; run: go generate ./internal/extregistry")
	}
}

// The Go side and the C side carry one revision and the same entries.
func TestBothSidesCarryTheSameData(t *testing.T) {
	f, err := Parse(read(t, yamlPath))
	if err != nil {
		t.Fatal(err)
	}
	rev := extregistry.Revision(f)
	if rev != extregistry.Default().Revision() {
		t.Fatalf("the embedded registry has revision %s, the file %s", extregistry.Default().Revision(), rev)
	}
	h := string(read(t, cPath))
	if !strings.Contains(h, `#define KINGRES_EXT_REGISTRY_REVISION "`+rev+`"`) {
		t.Error("the header has another revision")
	}
	for _, e := range f.Entries {
		if !strings.Contains(h, `{"`+e.Name+`", `) {
			t.Errorf("the header lacks %s", e.Name)
		}
		if got, ok := extregistry.Default().Lookup(e.Name); !ok || got.Status != e.Status {
			t.Errorf("the embedded registry differs for %s", e.Name)
		}
	}
	if strings.Count(h, "\n\t{\"") != len(f.Entries) {
		t.Error("the header has another number of entries")
	}
	// The header maps statuses and placements to their enumerators.
	for _, want := range []string{`{"citus", KS_EXT_REFUSED, KS_EXT_PLACEMENT_EVERYWHERE,`, `{"plpgsql", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE,`,
		`{"pg_stat_statements", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_PER_NODE,`, `{"pg_partman", KS_EXT_REFUSED,`} {
		if !strings.Contains(h, want) {
			t.Errorf("the header lacks %s", want)
		}
	}
	if !strings.Contains(h, `"KE002"`) || !strings.Contains(h, `"pg_stat_statements"`) {
		t.Error("the header lacks the refusal codes or the libraries")
	}
}

func TestParseIsStrict(t *testing.T) {
	good := "revision: 1\nentries:\n  - name: a\n    summary: s\n    description: A short paragraph about a.\n    status: supported\n    classes: [pureTypes]\n    placement: everywhere\n    versions: [{major: 18, versions: [\"1\"], default: \"1\"}]\n"
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatalf("a good file is refused: %v", err)
	}
	for name, bad := range map[string]string{
		"unknown field": good + "    colour: red\n",
		"invalid":       strings.Replace(good, "status: supported", "status: maybe", 1),
		"not yaml":      "revision: [",
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%s: the file was accepted", name)
		}
	}
}

// An entry without a description is not generated, whatever its status: the generator names the entry and the missing field.
func TestParseFailsOnAMissingDescription(t *testing.T) {
	const withDescription = "    description: A short paragraph about a.\n"
	const head = "revision: 1\nentries:\n"
	good := "  - name: a\n    summary: s\n" + withDescription + "    status: supported\n    classes: [pureTypes]\n    placement: everywhere\n    versions: [{major: 18, versions: [\"1\"], default: \"1\"}]\n"
	refused := "  - name: r\n    summary: s\n" + withDescription + "    status: refused\n    classes: [refused]\n    overlaps: sharding\n    placement: everywhere\n    reason: Duplicates sharding.\n    sqlState: KE002\n"
	if _, err := Parse([]byte(head + good + refused)); err != nil {
		t.Fatalf("a described file is refused: %v", err)
	}
	for name, bad := range map[string]string{
		"supported without": head + strings.Replace(good, withDescription, "", 1) + refused,
		"refused without":   head + good + strings.Replace(refused, withDescription, "", 1),
		"supported empty":   head + strings.Replace(good, withDescription, "    description: \"\"\n", 1) + refused,
		"too long":          head + strings.Replace(good, "A short paragraph about a.", strings.Repeat("a", extregistry.MaxDescription+1), 1) + refused,
	} {
		_, err := Parse([]byte(bad))
		if err == nil || !strings.Contains(err.Error(), "description") {
			t.Errorf("%s: the file must be refused with a message about the description, got %v", name, err)
		}
	}
	// A conflict that only one side lists is refused, and the message says that a conflict is mutual.
	oneSided := head + strings.Replace(good, withDescription, withDescription+"    extensionConflicts: [{name: r, text: both}]\n", 1) + refused
	if _, err := Parse([]byte(oneSided)); err == nil || !strings.Contains(err.Error(), "mutual") {
		t.Errorf("a one-sided conflict: %v", err)
	}
	both := strings.Replace(refused, withDescription, withDescription+"    extensionConflicts: [{name: a, text: both}]\n", 1)
	if _, err := Parse([]byte(strings.Replace(oneSided, refused, both, 1))); err != nil {
		t.Errorf("a mutual conflict is refused: %v", err)
	}
}

func TestRunCheckFailsOnAStaleFile(t *testing.T) {
	_ = read(t, yamlPath) // skips where the registry files are not beside the test binary
	dir := t.TempDir()
	stale := dir + "/registry_gen.go"
	if err := os.WriteFile(stale, []byte("package extregistry\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(yamlPath, stale, "", true); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("run -check on a stale file: %v", err)
	}
	if err := run(yamlPath, goPath, cPath, true); err != nil {
		t.Fatalf("run -check on the current files: %v", err)
	}
	out := dir + "/out.go"
	if err := run(yamlPath, out, dir+"/out.h", false); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(t, out), read(t, goPath)) {
		t.Error("run wrote another file than the checked-in one")
	}
}

// The check of a staged extensions folder (the layout in kingres/extensions/README.md): a bundled entry that is not contrib needs its files, below
// extensions/ of the staged tree, with the digests of the registry; a file that no entry lists is refused. The entry is a fixture of this test, not
// an entry of the registry.
func TestCheckStage(t *testing.T) {
	content := []byte("a fixture file of the test\n")
	sum := sha256.Sum256(content)
	f := extregistry.File{Revision: 1, Entries: []extregistry.Entry{
		{Name: "fixture_bundled", Status: "supported", Bundled: true, TestedVersion: "1.0",
			Versions: []extregistry.MajorVersions{{Major: 18, Versions: []string{"1.0"}, Default: "1.0"}},
			Files:    []extregistry.BundledFile{{Major: 18, Path: "$extdir/fixture_bundled/fixture.so", SHA256: hex.EncodeToString(sum[:])}}},
		{Name: "fixture_contrib", Status: "supported", Bundled: true, Contrib: true, TestedVersion: "1.0"},
	}}
	stage := t.TempDir()
	put := func(rel string, b []byte) {
		t.Helper()
		p := filepath.Join(stage, "extensions", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // a test directory
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil { //nolint:gosec // a test file
			t.Fatal(err)
		}
	}
	if p := CheckStage(f, stage, 18); len(p) != 1 || !strings.Contains(p[0], "fixture_bundled: missing") {
		t.Errorf("an empty folder: %v", p)
	}
	put("fixture_bundled/fixture.so", content)
	if p := CheckStage(f, stage, 18); len(p) != 0 {
		t.Errorf("the staged tree is what the registry says: %v", p)
	}
	put("fixture_bundled/fixture.so", []byte("another build\n"))
	if p := CheckStage(f, stage, 18); len(p) != 1 || !strings.Contains(p[0], "fixture_bundled: mismatch") {
		t.Errorf("another digest: %v", p)
	}
	put("fixture_bundled/fixture.so", content)
	put("other/extra.so", []byte("x"))
	if p := CheckStage(f, stage, 18); len(p) != 1 || !strings.Contains(p[0], "other/extra.so is staged and no entry of the registry lists it") {
		t.Errorf("a file that nobody lists: %v", p)
	}
	if p := CheckStage(f, stage, 19); len(p) == 0 {
		t.Errorf("a major that the entry has no files for is not silently fine: %v", p)
	}
	if err := runStage(yamlPath, stage, 0, extregistry.DefaultPlatform); err == nil {
		t.Error("-stage needs -major")
	}
}

// A file that only another major lists is not listed for this one: a stale file of the 18 build in the tree of the 19 build is found.
func TestCheckStageListsTheFilesOfTheMajorOnly(t *testing.T) {
	c18, c19 := []byte("script of 18\n"), []byte("script of 19\n")
	s18, s19 := sha256.Sum256(c18), sha256.Sum256(c19)
	f := extregistry.File{Revision: 1, Entries: []extregistry.Entry{{Name: "fx", Status: "supported", Bundled: true, TestedVersion: "18.1",
		Versions: []extregistry.MajorVersions{{Major: 18, Versions: []string{"18.1"}, Default: "18.1"}, {Major: 19, Versions: []string{"19.0"}, Default: "19.0"}},
		Files: []extregistry.BundledFile{
			{Major: 18, Path: "$extdir/fx/fx--18.1.sql", SHA256: hex.EncodeToString(s18[:])},
			{Major: 19, Path: "$extdir/fx/fx--19.0.sql", SHA256: hex.EncodeToString(s19[:])}}}}}
	stage := t.TempDir()
	for name, b := range map[string][]byte{"fx--18.1.sql": c18, "fx--19.0.sql": c19} {
		p := filepath.Join(stage, "extensions", "fx", name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)           //nolint:gosec // a test directory
		if err := os.WriteFile(p, b, 0o644); err != nil { //nolint:gosec // a test file
			t.Fatal(err)
		}
	}
	p := CheckStage(f, stage, 19)
	if len(p) != 1 || !strings.Contains(p[0], "fx/fx--18.1.sql is staged and no entry of the registry lists it") {
		t.Errorf("a file of the other major: %v", p)
	}
}

// The stage check of a platform compares with the digests of that platform: the default platform's set is not accepted for it, its own set is.
func TestCheckStageUsesTheDigestsOfThePlatform(t *testing.T) {
	deb, el9 := []byte("built on ubuntu\n"), []byte("built on el9\n")
	sd, se := sha256.Sum256(deb), sha256.Sum256(el9)
	f := extregistry.File{Revision: 1, Entries: []extregistry.Entry{{Name: "fx", Status: "supported", Bundled: true, TestedVersion: "1",
		Versions: []extregistry.MajorVersions{{Major: 18, Versions: []string{"1"}, Default: "1"}},
		Files: []extregistry.BundledFile{
			{Major: 18, Path: "$extdir/fx/fx.so", SHA256: hex.EncodeToString(sd[:])},
			{Major: 18, Path: "$extdir/fx/fx.so", SHA256: hex.EncodeToString(se[:]), Platform: "el9"}}}}}
	stage := t.TempDir()
	put := func(b []byte) {
		p := filepath.Join(stage, "extensions", "fx", "fx.so")
		_ = os.MkdirAll(filepath.Dir(p), 0o755)           //nolint:gosec // a test directory
		if err := os.WriteFile(p, b, 0o644); err != nil { //nolint:gosec // a test file
			t.Fatal(err)
		}
	}
	put(deb)
	if p := CheckStagePlatform(f, stage, 18, extregistry.DefaultPlatform); len(p) != 0 {
		t.Errorf("the default set for the default platform: %v", p)
	}
	if p := CheckStagePlatform(f, stage, 18, "el9"); len(p) != 1 || !strings.Contains(p[0], "mismatch") {
		t.Errorf("the default set must not be accepted for el9: %v", p)
	}
	put(el9)
	if p := CheckStagePlatform(f, stage, 18, "el9"); len(p) != 0 {
		t.Errorf("its own set for el9: %v", p)
	}
	if p := CheckStagePlatform(f, stage, 18, extregistry.DefaultPlatform); len(p) != 1 {
		t.Errorf("the el9 build is not the default platform's: %v", p)
	}
	if p := CheckStagePlatform(f, stage, 18, "el10"); len(p) == 0 || !strings.Contains(p[0], "no digests") {
		t.Errorf("a platform without a set fails closed: %v", p)
	}
}
