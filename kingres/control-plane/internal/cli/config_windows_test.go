// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build windows

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The config file of a user is written with an access list for that user alone, and a file that
// others can use is refused, as a file with a loose mode is on Unix.
func TestWindowsConfigFileAccessList(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cli.json")
	cf := &ConfigFile{Current: "a", Profiles: map[string]Profile{"a": {URL: "https://x:8091", Token: "t"}}}
	if err := cf.Save(path); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err != nil {
		t.Fatalf("a file we wrote is refused: %v", err)
	}
	// icacls shows the list: no inherited entry, one entry for the current user.
	out, err := exec.Command("icacls", path).CombinedOutput()
	if err != nil {
		t.Skipf("icacls: %v", err)
	}
	lines := 0
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, "(") && strings.Contains(l, ")") && strings.Contains(l, "\\") {
			lines++
			if strings.Contains(l, "(I)") {
				t.Fatalf("an inherited entry is left: %s", l)
			}
		}
	}
	if lines != 1 {
		t.Fatalf("access list:\n%s", out)
	}
	// Let Everyone read it: the file is refused.
	if out, err := exec.Command("icacls", path, "/grant", "*S-1-1-0:R").CombinedOutput(); err != nil {
		t.Skipf("icacls grant: %v %s", err, out)
	}
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "can be used by") {
		t.Fatalf("a file that Everyone can read was accepted: %v", err)
	}
	// Saving again puts the list right.
	if err := cf.Save(path); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err != nil {
		t.Fatalf("after a new save: %v", err)
	}
	// No temporary file is left.
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("left %s", e.Name())
		}
	}
}
