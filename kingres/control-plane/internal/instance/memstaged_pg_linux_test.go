// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

func managedText(t *testing.T, m *instance.Manager, id int) string {
	t.Helper()
	d, _ := m.DataDir(id)
	b, err := os.ReadFile(filepath.Join(d, "kingres-managed.conf"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// 13.1: a staged record changes nothing until a restart that adopts it; a plain restart and a plain start leave it pending; the adopting restart
// folds it into the managed settings and the instance runs the new values.
func TestAStagedMemoryChangeWaitsForAnAdoptingRestart(t *testing.T) {
	in := pgtest.Start(t, nil)
	m := in.Manager
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cur, err := m.Settings(1)
	if err != nil {
		t.Fatal(err)
	}
	cur.MemoryMegabytes = 1024
	if err := m.WriteManaged(1, cur); err != nil {
		t.Fatal(err)
	}
	before := managedText(t, m, 1)
	if err := m.Stage(1, instance.MemoryState{MemoryMegabytes: 2048, MemoryShareMB: 2048}, 7, "rev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if managedText(t, m, 1) != before {
		t.Fatal("a stage wrote the configuration file")
	}
	// A plain restart takes up the values in force and leaves the record pending.
	if err := m.Restart(ctx, 1); err != nil {
		t.Fatal(err)
	}
	s, _ := m.Settings(1)
	if s.Staged == nil || s.MemoryMegabytes != 1024 || managedText(t, m, 1) != before {
		t.Fatalf("a plain restart adopted the record: %+v", s)
	}
	// The restart that an administrator asked for adopts it.
	res, err := m.RestartAdoptStaged(ctx, 1)
	if err != nil || !res.Adopted || res.RolledBack {
		t.Fatalf("adopt: %+v %v", res, err)
	}
	s, _ = m.Settings(1)
	if s.Staged != nil || s.MemoryMegabytes != 2048 || s.MemoryShareMB != 2048 {
		t.Fatalf("after the adoption: %+v", s)
	}
	if !strings.Contains(managedText(t, m, 1), "shared_buffers = '512MB'") {
		t.Fatalf("the instance does not run the new values:\n%s", managedText(t, m, 1))
	}
	// Nothing staged: the adopting restart is a restart.
	if res, err = m.RestartAdoptStaged(ctx, 1); err != nil || res.Adopted {
		t.Fatalf("nothing to adopt: %+v %v", res, err)
	}
}

// 13.2: an instance that does not start with the new values gets the settings in force back, starts, and the record is gone.
func TestAStagedChangeThatDoesNotStartIsRolledBack(t *testing.T) {
	in := pgtest.Start(t, nil)
	m := in.Manager
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cur, _ := m.Settings(1)
	cur.MemoryMegabytes = 1024
	if err := m.WriteManaged(1, cur); err != nil {
		t.Fatal(err)
	}
	// A value that PostgreSQL refuses while it reads its configuration (work_mem has a minimum of 64kB), so the start fails before any memory
	// is allocated. Never ask here for more memory than a machine has: with vm.overcommit_memory = 1 the kernel grants it and the server takes it.
	if err := m.Stage(1, instance.MemoryState{MemoryMegabytes: 2048, Extra: map[string]string{"work_mem": "1kB"}}, 8, "rev", time.Now()); err != nil {
		t.Fatal(err)
	}
	res, err := m.RestartAdoptStaged(ctx, 1)
	if err != nil || !res.Adopted || !res.RolledBack {
		t.Fatalf("rollback: %+v %v", res, err)
	}
	s, _ := m.Settings(1)
	if s.Staged != nil || s.MemoryMegabytes != 1024 {
		t.Fatalf("the settings in force were not restored: %+v", s)
	}
	up, _ := m.Running(ctx, 1)
	if !up {
		t.Fatal("the instance is not running after the rollback")
	}
	if strings.Contains(managedText(t, m, 1), "'1kB'") || !strings.Contains(managedText(t, m, 1), "shared_buffers = '256MB'") {
		t.Fatalf("the file is not the one in force:\n%s", managedText(t, m, 1))
	}
}

// A revert removes the record and nothing else.
func TestUnstageRemovesTheRecordOnly(t *testing.T) {
	in := pgtest.Start(t, nil)
	m := in.Manager
	if ok, err := m.Unstage(1); err != nil || ok {
		t.Fatalf("nothing staged: %v %v", ok, err)
	}
	before := managedText(t, m, 1)
	if err := m.Stage(1, instance.MemoryState{MemoryMegabytes: 4096}, 1, "r", time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, err := m.Unstage(1); err != nil || !ok {
		t.Fatalf("unstage: %v %v", ok, err)
	}
	s, _ := m.Settings(1)
	if s.Staged != nil || managedText(t, m, 1) != before {
		t.Fatalf("revert changed more than the record: %+v", s)
	}
}
