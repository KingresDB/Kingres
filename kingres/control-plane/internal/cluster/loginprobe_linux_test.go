// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package cluster

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// A standby whose copy is being made has no database cluster in its directory yet: it does not run, and it does not stop the list of the running instances.
func TestRunningInstancesPassOverAnUnfinishedCopy(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
cmd=$1; shift
D=""
while [ $# -gt 0 ]; do if [ "$1" = "-D" ]; then D=$2; fi; shift; done
[ "$cmd" = status ] || exit 0
[ -f "$D/PG_VERSION" ] || exit 4
[ -f "$D/postmaster.pid" ] && exit 0
exit 3
`
	for _, p := range []string{"initdb", "pg_ctl", "postgres", "pg_basebackup", "pg_rewind"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte(script), 0o755); err != nil { //nolint:gosec // a stand-in
			t.Fatal(err)
		}
	}
	svc, err := New(Config{DataDir: root, BinDir: bin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := svc.Manager()
	for id, port := range map[int]int{1: 5401, 101: 5402} {
		data, _ := m.DataDir(id)
		if err := os.MkdirAll(data, 0o700); err != nil {
			t.Fatal(err)
		}
		dir, _ := m.Dir(id)
		mk, _ := json.Marshal(instance.Marker{NodeID: id, Port: port, CreatedAt: time.Now(), Magic: "kingresd-instance-v1"})
		if err := os.WriteFile(filepath.Join(dir, instance.MarkerName), mk, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := m.DataDir(1)
	for _, f := range []string{"PG_VERSION", "postmaster.pid"} {
		// the process id of this test is alive, so the lock file is not taken for a stale one
		if err := os.WriteFile(filepath.Join(data, f), []byte("18"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.WriteRole(1, instance.Role{Group: 1, Role: instance.RolePrimary, Origin: instance.OriginOwn}); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteRole(101, instance.Role{Group: 2, Role: instance.RoleStandby, Origin: instance.OriginCopy}); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkCopyUnfinished(101); err != nil {
		t.Fatal(err)
	}
	got, err := svc.RunningInstances(context.Background())
	if err != nil || !slices.Equal(got, []int{1}) {
		t.Fatalf("RunningInstances = %v, %v; want [1]", got, err)
	}
}
