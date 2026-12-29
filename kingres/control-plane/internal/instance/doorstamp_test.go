// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A proof of the shut door may be kept only while the postmaster and the file are the ones it was made against, and only for a file that shuts the database.
func TestDoorStamp(t *testing.T) {
	m := &Manager{root: t.TempDir()}
	data, err := m.DataDir(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	const db = "kingres_transfer_1_07f2a740"
	hba, pid := filepath.Join(data, "pg_hba.conf"), filepath.Join(data, "postmaster.pid")
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	write := func(path, text string, when time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	shut := "local     \"" + db + "\" all reject\nhost      \"" + db + "\" all all reject\nlocal   all  all  peer\n"
	write(hba, shut, at)
	if _, ok := m.DoorStamp(1, db); ok {
		t.Error("a stamp without a running postmaster")
	}
	write(pid, "100\n/d\n1700000000\n5432\n", at)
	first, ok := m.DoorStamp(1, db)
	if !ok {
		t.Fatal("no stamp for a file that shuts the database")
	}
	// what the postmaster appends while it runs does not change the stamp
	write(pid, "100\n/d\n1700000000\n5432\nready\n", at.Add(time.Second))
	if again, _ := m.DoorStamp(1, db); again != first {
		t.Error("the stamp changes while the postmaster and the file stay")
	}
	write(hba, shut, at.Add(time.Second))
	if again, _ := m.DoorStamp(1, db); again == first {
		t.Error("a file written again keeps the stamp")
	}
	write(hba, shut, at)
	write(pid, "101\n/d\n1700000100\n5432\n", at)
	if again, _ := m.DoorStamp(1, db); again == first {
		t.Error("a new postmaster keeps the stamp")
	}
	if _, ok := m.DoorStamp(1, "kingres_transfer_2_07f2a740"); ok {
		t.Error("a stamp for a database that the file does not shut")
	}
	write(hba, "local   all  all  peer\n", at)
	if _, ok := m.DoorStamp(1, db); ok {
		t.Error("a stamp for a file without the closed lines")
	}
}

// The write of the transfer rules leaves a file alone that says so already, and never one of a held instance.
func TestRulesUnchanged(t *testing.T) {
	data := t.TempDir()
	if rulesUnchanged(data, "a\n") {
		t.Error("a missing file is unchanged")
	}
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !rulesUnchanged(data, "a\n") || rulesUnchanged(data, "b\n") {
		t.Error("the text of the file is not compared")
	}
	if err := os.WriteFile(filepath.Join(data, hbaBackupName), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rulesUnchanged(data, "a\n") {
		t.Error("a held instance is left alone")
	}
}
