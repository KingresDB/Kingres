// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

// epochService is a cluster service with instance directories and no PostgreSQL.
func epochService(t *testing.T, roles map[int]instance.Role) (*cluster.Service, string) {
	t.Helper()
	bin, data := t.TempDir(), t.TempDir()
	for _, p := range []string{"initdb", "pg_ctl"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	svc, err := cluster.New(cluster.Config{DataDir: data, BinDir: bin, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for id, r := range roles {
		dir, err := svc.Manager().Dir(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, instance.MarkerName), []byte(fmt.Sprintf(`{"nodeId":%d,"port":5432,"magic":"kingresd-instance-v1"}`, id)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := svc.Manager().WriteRole(id, r); err != nil {
			t.Fatal(err)
		}
	}
	return svc, data
}

func primaryRole(group int32, epoch int64) instance.Role {
	return instance.Role{Group: group, Role: instance.RolePrimary, Origin: instance.OriginOwn, Epoch: epoch}
}

// A directory with standby.signal is no primary for the epochs, and only a primary takes one.
func TestEpochWiringOnDirectories(t *testing.T) {
	svc, _ := epochService(t, map[int]instance.Role{1: primaryRole(0, 3), 2: primaryRole(1, 4)})
	dd, err := svc.Manager().DataDir(2)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dd, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dd, "standby.signal"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := epochDirectories(svc); !slices.Equal(got, []int32{0}) {
		t.Fatalf("epoch directories %v", got)
	}
	if roleEpoch(svc, 0) != 3 || roleEpoch(svc, 1) != 0 {
		t.Fatalf("epochs %d %d", roleEpoch(svc, 0), roleEpoch(svc, 1))
	}
	if err := setRoleEpoch(svc, 1, 9); err == nil {
		t.Fatal("an epoch was written to a directory that would start as a standby")
	}
	if err := setRoleEpoch(svc, 0, 5); err != nil || roleEpoch(svc, 0) != 5 {
		t.Fatal(err, roleEpoch(svc, 0))
	}
}

// After a run without epochs the primaries of the groups that version gave to this server lose their old epoch, and only they.
func TestVoidEpochsAfterRollbackWiring(t *testing.T) {
	svc, data := epochService(t, map[int]instance.Role{1: primaryRole(0, 3), 2: primaryRole(1, 4)})
	dir := filepath.Join(data, leaseDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for p, content := range map[string]string{
		leaseMarkerPath(data):                "x",
		filepath.Join(dir, lease.GrantsFile): `{"version":1,"grants":[{"group":0,"holder":"me","durationMs":1},{"group":1,"holder":"other","durationMs":1}]}`,
	} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := voidEpochsAfterRollback(svc, data, "me", slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	if roleEpoch(svc, 0) != 0 || roleEpoch(svc, 1) != 4 {
		t.Fatalf("epochs %d %d", roleEpoch(svc, 0), roleEpoch(svc, 1))
	}
}
