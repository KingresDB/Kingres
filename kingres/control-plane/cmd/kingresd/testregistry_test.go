// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"io"
	"log/slog"
	"testing"
)

// The hook adds one library to the registry, only when the variable is set, and an invalid name is ignored.
func TestTestRegistryHook(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Setenv(testPreloadLibraryEnv, "")
	if r, _ := testRegistry(log); r != nil {
		t.Fatal("no variable, no hook")
	}
	for _, bad := range []string{"Bad Name", "pg_stat_statements", "kingres_shard", "pgaudit"} {
		t.Setenv(testPreloadLibraryEnv, bad)
		if r, _ := testRegistry(log); r != nil {
			t.Fatalf("%q is not on the list of the hook", bad)
		}
	}
	for _, good := range []string{"auto_explain", "pg_prewarm"} {
		t.Setenv(testPreloadLibraryEnv, good)
		r, lib := testRegistry(log)
		if r == nil || lib != good {
			t.Fatalf("the hook did not make a registry for %s", good)
		}
		if libs := r.PreloadLibraries(); len(libs) != 2 || libs[1] != good {
			t.Errorf("libraries %v", libs)
		}
	}
}
