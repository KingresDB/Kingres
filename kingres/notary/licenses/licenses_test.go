// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package licenses holds the licence texts of the third-party modules that link into kingres-notary. The package of the program ships this directory.
// The test fails when a linked module has no licence file here, or the list is out of date: run scripts/gen-licenses.sh.
package licenses

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestEveryLinkedModuleHasItsLicenceText(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go tool")
	}
	cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{.Path}} {{.Version}}{{end}}", "../cmd/kingres-notary")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	if b, err := os.ReadFile("MODULES.txt"); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			f := strings.Fields(l)
			if len(f) >= 2 {
				have[f[0]+" "+f[1]] = true
			}
		}
	} else {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var missing []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 || strings.HasPrefix(f[0], "github.com/KingresDB/") || seen[l] {
			continue
		}
		seen[l] = true
		if !have[l] {
			missing = append(missing, l+" (not in MODULES.txt)")
		}
		ents, _ := os.ReadDir(filepath.FromSlash(f[0]))
		found := false
		for _, e := range ents {
			n := strings.ToUpper(e.Name())
			if strings.HasPrefix(n, "LICENSE") || strings.HasPrefix(n, "LICENCE") || strings.HasPrefix(n, "COPYING") || strings.HasPrefix(n, "UNLICENSE") {
				found = true
			}
		}
		if !found {
			missing = append(missing, f[0]+" (no licence file)")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("run scripts/gen-licenses.sh; missing:\n%s", strings.Join(missing, "\n"))
	}
	for _, mpl := range []string{"github.com/hashicorp/hcl", "github.com/hashicorp/golang-lru/v2"} {
		b, err := os.ReadFile(filepath.Join(filepath.FromSlash(mpl), "LICENSE"))
		if err != nil || !strings.Contains(string(b), "Mozilla Public License") {
			t.Fatalf("%s: the MPL-2.0 text must ship (the owner accepted the licence on that condition): %v", mpl, err)
		}
	}
}
