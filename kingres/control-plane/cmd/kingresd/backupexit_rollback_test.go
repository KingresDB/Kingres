// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The local rollback of a restore takes the lock of the data directory: with a kingresd running it refuses, and says to stop it.
func TestRestoreRollbackLocalRefusesWhileKingresdRuns(t *testing.T) {
	dir := t.TempDir()
	m, err := instance.New(instance.Options{Root: t.TempDir(), BinDir: rollbackBinDir(t), SocketDir: t.TempDir()})
	if err != nil {
		t.Skipf("no instance manager in this environment: %v", err)
	}
	unlock, err := lockDataDirOpts(dir, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var out bytes.Buffer
	err = restoreRollbackLocal(config.Config{DataDir: dir}, m, backupExitArgs{kind: kindRestoreRollback, instance: 5, confirm: "5 rollback", reason: "x"}, "tester", &out)
	if err == nil || !strings.Contains(err.Error(), "stop kingresd") {
		t.Fatalf("a rollback beside a running kingresd: %v", err)
	}
}

// With the lock free the command goes on to the journal: a server with no restore says so and changes nothing.
func TestRestoreRollbackLocalNeedsARestoreOnThisServer(t *testing.T) {
	dir := t.TempDir()
	m, err := instance.New(instance.Options{Root: t.TempDir(), BinDir: rollbackBinDir(t), SocketDir: t.TempDir()})
	if err != nil {
		t.Skipf("no instance manager in this environment: %v", err)
	}
	var out bytes.Buffer
	err = restoreRollbackLocal(config.Config{DataDir: dir}, m, backupExitArgs{kind: kindRestoreRollback, instance: 5, confirm: "5 rollback", reason: "x"}, "tester", &out)
	if err == nil || !strings.Contains(err.Error(), "no restore of a cluster or of an instance is under way") {
		t.Fatalf("a server without a journal: %v", err)
	}
	if err := restoreRollbackLocal(config.Config{DataDir: dir}, m, backupExitArgs{kind: kindRestoreRollback, instance: 5, confirm: "yes", reason: "x"}, "tester", &out); err == nil || !strings.Contains(err.Error(), "typed confirmation") {
		t.Fatalf("a wrong confirmation: %v", err)
	}
}

// rollbackBinDir is the PostgreSQL installation of the run (KINGRES_PG_BIN) when there is one: the manager needs initdb to exist, and the commands under test
// never start an instance. Without it the manager cannot be made and the tests skip.
func rollbackBinDir(t *testing.T) string {
	if d := os.Getenv("KINGRES_PG_BIN"); d != "" {
		return d
	}
	return t.TempDir()
}
