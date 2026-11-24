// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build linux

package instance_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

func realManager(t *testing.T) (*instance.Manager, string) {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL installation")
	}
	root, err := os.MkdirTemp(os.Getenv("KINGRES_TEST_ROOT"), "kgp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	m, err := instance.New(instance.Options{Root: root, BinDir: pgtest.BinDir(), StartTimeout: time.Minute, StopTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return m, root
}

// The library check finds a library of the installation, gives its digest, and reports a name that is not there as missing.
func TestLibraryLooksIntoTheInstallation(t *testing.T) {
	m, _ := realManager(t)
	ctx := context.Background()
	lf, err := m.Library(ctx, "pg_stat_statements")
	if err != nil || !lf.Exists || len(lf.SHA256) != 64 || !strings.HasSuffix(lf.Path, "pg_stat_statements.so") {
		t.Fatalf("pg_stat_statements: %+v %v", lf, err)
	}
	again, _ := m.Library(ctx, "pg_stat_statements")
	if again.SHA256 != lf.SHA256 {
		t.Fatal("the digest is not stable")
	}
	if lf, err := m.Library(ctx, "no_such_library"); err != nil || lf.Exists || lf.SHA256 != "" {
		t.Fatalf("no_such_library: %+v %v", lf, err)
	}
	if _, err := m.Library(ctx, "../etc/passwd"); err == nil {
		t.Fatal("a path was accepted as a library name")
	}
}

// The scratch instance starts with a list that loads, and reports the log of a list that does not; neither leaves a directory behind.
func TestScratchStartOnARealInstallation(t *testing.T) {
	m, root := realManager(t)
	ctx := context.Background()
	ok, err := m.ScratchStart(ctx, []string{"pg_stat_statements"}, 16)
	if err != nil || !ok.OK {
		t.Fatalf("a list that loads: %+v %v", ok, err)
	}
	bad, err := m.ScratchStart(ctx, []string{"pg_stat_statements", "no_such_library"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if bad.OK || !strings.Contains(bad.Log, "no_such_library") {
		t.Fatalf("a list with a missing library: %+v", bad)
	}
	left, _ := os.ReadDir(root)
	for _, e := range left {
		if strings.HasPrefix(e.Name(), "scratch-preload-") {
			t.Errorf("the scratch directory %s was left behind", e.Name())
		}
	}
	if _, err := m.ScratchStart(ctx, []string{"Bad;Name"}, 0); err == nil {
		t.Fatal("an invalid library name was accepted")
	}
}

// A server that joins gets the cluster's extra libraries before its instance exists: the managed file that Init writes has them, in the order given.
func TestInitAfterSeedingRendersTheExtraLibraries(t *testing.T) {
	m, _ := realManager(t)
	if err := m.SetExtraPreload([]string{"pg_stat_statements"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Init(context.Background(), instance.Spec{ID: 1, SuperuserPassword: "x", Settings: instance.ManagedSettings{Port: pgtest.FreePort(t)}}); err != nil {
		t.Fatal(err)
	}
	data, err := m.DataDir(1)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(data + "/kingres-managed.conf")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf), "shared_preload_libraries") || !strings.Contains(string(conf), "pg_stat_statements") {
		t.Fatalf("the managed file has no extra library:\n%s", conf)
	}
}
