// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

const (
	yamlPath = "../../../../extensions/extensions.yaml"
	goPath   = "../registry_gen.go"
	cPath    = "../../../../extensions/ext_registry.h"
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
		t.Error("kingres/extensions/ext_registry.h is stale; run: go generate ./internal/extregistry")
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
	good := "revision: 1\nentries:\n  - name: a\n    summary: s\n    status: supported\n    classes: [pureTypes]\n    placement: everywhere\n    versions: [{major: 18, versions: [\"1\"], default: \"1\"}]\n"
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
