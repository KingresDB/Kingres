// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package cluster

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// A joining server gets the cluster's extra preload libraries before its instance is created, and a repeated request changes nothing.
func TestSeedPreloadWritesTheClusterListOnce(t *testing.T) {
	bin := t.TempDir()
	for _, p := range []string{"initdb", "pg_ctl"} {
		if err := os.WriteFile(filepath.Join(bin, p), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec // a test script
			t.Fatal(err)
		}
	}
	m, err := instance.New(instance.Options{Root: t.TempDir(), BinDir: bin})
	if err != nil {
		t.Fatal(err)
	}
	if err := seedPreload(m, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := m.ExtraPreload(); err != nil || got != nil {
		t.Fatalf("an empty list writes nothing: %v %v", got, err)
	}
	for i := 0; i < 2; i++ {
		if err := seedPreload(m, []string{"pgaudit", "pg_cron"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := m.ExtraPreload()
	if err != nil || strings.Join(got, ",") != "pgaudit,pg_cron" {
		t.Fatalf("%v %v", got, err)
	}
	if l := m.PreloadList(1); !strings.HasSuffix(l, "pgaudit,pg_cron") {
		t.Errorf("the list of an instance is %q", l)
	}
	if err := seedPreload(m, []string{"Bad;Name"}); err == nil {
		t.Fatal("an invalid library name was written")
	}
}
