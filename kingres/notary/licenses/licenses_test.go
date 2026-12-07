// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package licenses holds the licence texts of the third-party modules that link into kingres-notary. The package of the program ships this directory.
// The test fails when a linked module has no licence file here, when the list or a text is not the one of the exact module version that the build
// links (the file is hashed against the licence file in the module of that version), or when the MPL-2.0 texts are missing. Run scripts/gen-licenses.sh.
package licenses

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func licenceFile(dir string) string {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		n := strings.ToUpper(e.Name())
		if !e.IsDir() && (strings.HasPrefix(n, "LICENSE") || strings.HasPrefix(n, "LICENCE") || strings.HasPrefix(n, "COPYING") || strings.HasPrefix(n, "UNLICENSE")) {
			return e.Name()
		}
	}
	return ""
}

func sum(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestEveryLinkedModuleHasItsLicenceTextOfTheExactVersion(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go tool")
	}
	cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}", "../cmd/kingres-notary")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	// MODULES.txt: module, version, kind, sha256 of the licence file
	rec := map[string][]string{}
	b, err := os.ReadFile("MODULES.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if f := strings.Fields(l); len(f) == 4 {
			rec[f[0]] = f
		}
	}
	seen := map[string]bool{}
	var problems []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.SplitN(l, "|", 3)
		if len(f) != 3 || strings.HasPrefix(f[0], "github.com/KingresDB/") || seen[f[0]] {
			continue
		}
		seen[f[0]] = true
		path, ver, dir := f[0], f[1], f[2]
		r, ok := rec[path]
		switch {
		case !ok:
			problems = append(problems, path+": not in MODULES.txt")
			continue
		case r[1] != ver:
			problems = append(problems, path+": MODULES.txt has version "+r[1]+", the build links "+ver)
			continue
		}
		name := licenceFile(dir)
		if name == "" {
			problems = append(problems, path+": the module has no licence file")
			continue
		}
		want := sum(filepath.Join(dir, name))
		if r[3] != want {
			problems = append(problems, path+": MODULES.txt records another licence hash than the file of "+ver)
		}
		if got := sum(filepath.Join(filepath.FromSlash(path), name)); got != want {
			problems = append(problems, path+": the shipped text is not the licence file of "+ver)
		}
	}
	for p := range rec {
		if !seen[p] {
			problems = append(problems, p+": in MODULES.txt but not linked any more")
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("run scripts/gen-licenses.sh:\n%s", strings.Join(problems, "\n"))
	}
	for _, mpl := range []string{"github.com/hashicorp/hcl", "github.com/hashicorp/golang-lru/v2"} {
		b, err := os.ReadFile(filepath.Join(filepath.FromSlash(mpl), "LICENSE"))
		if err != nil || !strings.Contains(string(b), "Mozilla Public License") {
			t.Fatalf("%s: the MPL-2.0 text must ship (the owner accepted the licence on that condition): %v", mpl, err)
		}
	}
}
