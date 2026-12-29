// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package cluster

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// A standby that runs and does not become consistent within the wait of pg_ctl does not end the start of kingresd; a
// primary that does not start still does.
func TestAStandbyThatIsNotConsistentDoesNotEndTheStart(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	flag := filepath.Join(bin, "up")
	script := "#!/bin/sh\ncase \"$1\" in\nstart) touch " + flag + "; echo 'server did not start in time' >&2; exit 1;;\nstatus) [ -e " + flag + " ] || exit 3;;\nesac\n"
	for _, name := range []string{"initdb", "pg_ctl", "postgres", "pg_basebackup", "pg_rewind"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil { //nolint:gosec // a stand-in
			t.Fatal(err)
		}
	}
	svc, err := New(Config{DataDir: root, BinDir: bin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := svc.Manager()
	dir, _ := m.Dir(NodeID)
	data, _ := m.DataDir(NodeID)
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	mk, _ := json.Marshal(instance.Marker{NodeID: NodeID, Port: 5432, CreatedAt: time.Now(), Magic: "kingresd-instance-v1"})
	for path, content := range map[string]string{
		filepath.Join(dir, instance.MarkerName): string(mk),
		filepath.Join(data, "PG_VERSION"):       "18\n",
		filepath.Join(data, "standby.signal"):   "",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.WriteRole(NodeID, instance.Role{Group: 1, Role: instance.RoleStandby, Origin: instance.OriginCopy}); err != nil {
		t.Fatal(err)
	}
	if err := svc.startWritable(context.Background()); err != nil {
		t.Fatalf("a standby that runs: %v", err)
	}
	if _, err := os.Stat(flag); err != nil {
		t.Fatal("the start was not tried")
	}
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteRole(NodeID, instance.Role{Group: 1, Role: instance.RolePrimary, Origin: instance.OriginOwn}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(data, "standby.signal")); err != nil {
		t.Fatal(err)
	}
	if err := svc.startWritable(context.Background()); err == nil {
		t.Fatal("a primary that does not start must be an error")
	}
}
