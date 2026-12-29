// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"testing"
)

// The operator's commands put the access rules back where a switchover left the hold rules, and do nothing where there are none.
func TestRestoreHeldRules(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "pgdata")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := RestoreHeldRules(dir); got || err != nil {
		t.Fatalf("nothing held: %t %v", got, err)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(data, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("pg_hba.conf", "held\n")
	write(hbaBackupName, "rules\n")
	if got, err := RestoreHeldRules(dir); !got || err != nil {
		t.Fatalf("held: %t %v", got, err)
	}
	b, err := os.ReadFile(filepath.Join(data, "pg_hba.conf"))
	if _, serr := os.Stat(filepath.Join(data, hbaBackupName)); err != nil || string(b) != "rules\n" || serr == nil {
		t.Fatalf("%q %v", b, err)
	}
}
