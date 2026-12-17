// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The owner of a config file: the current user and root are accepted, a third user is refused, with the file itself and with a symlink to it.
func TestConfigOwnerIsTheCurrentUserOrRoot(t *testing.T) {
	for _, c := range []struct {
		name         string
		owner, self  int
		symlink, bad bool
	}{
		{"own file", 1000, 1000, false, false},
		{"own file through a symlink", 1000, 1000, true, false},
		{"owned by root, run as a user", 0, 1000, false, false},
		{"owned by root, through a symlink", 0, 1000, true, false},
		{"run as root, file of a user", 1000, 0, false, true},
		{"a third user", 1001, 1000, false, true},
		{"a symlink to a file of a third user", 1001, 1000, true, true},
	} {
		err := checkConfigOwner("c.json", c.owner, c.self, c.symlink)
		if (err != nil) != c.bad {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if err != nil {
			msg := err.Error()
			if !strings.Contains(msg, "another user") || !strings.Contains(msg, "KINGRES_CONFIG") || (c.symlink && !strings.Contains(msg, "symlink")) {
				t.Errorf("%s: the message does not say what to do: %s", c.name, msg)
			}
		}
	}
}

// LoadConfig reaches the refusals: a file (and a symlink to a file) of a user who is not the current one is refused, and the current one's loads.
func TestLoadConfigRefusesAFileOfAnotherUser(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	if err := os.WriteFile(real, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	owner := currentUID()
	if owner == 0 {
		t.Skip("a file of root is accepted")
	}
	// the file belongs to the process: it loads
	if _, err := LoadConfig(real); err != nil {
		t.Fatalf("own file: %v", err)
	}
	// the process becomes another (non-root) user
	prev := currentUID
	currentUID = func() int { return owner + 1 }
	t.Cleanup(func() { currentUID = prev })
	if _, err := LoadConfig(real); err == nil || !strings.Contains(err.Error(), "owned by another user") {
		t.Errorf("a file of another user: %v", err)
	}
	if _, err := LoadConfig(link); err == nil || !strings.Contains(err.Error(), "symlink to a file owned by another user") {
		t.Errorf("a symlink to a file of another user: %v", err)
	}
}
