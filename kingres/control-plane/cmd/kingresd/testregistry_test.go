// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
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
	base := extregistry.Default().PreloadLibraries()
	for _, good := range []string{"auto_explain", "pg_prewarm"} {
		t.Setenv(testPreloadLibraryEnv, good)
		r, lib := testRegistry(log)
		if r == nil || lib != good {
			t.Fatalf("the hook did not make a registry for %s", good)
		}
		// the shipped list (the fixed head and the libraries of the entries of the registry) with the library of the hook after it: the count is not typed here
		libs := r.PreloadLibraries()
		if len(libs) != len(base)+1 || libs[len(libs)-1] != good {
			t.Errorf("libraries %v, want %v and then %s", libs, base, good)
		}
		for i, l := range base {
			if libs[i] != l {
				t.Errorf("libraries %v, want %v and then %s", libs, base, good)
				break
			}
		}
		t.Logf("the registry with the hook for %s has %d preload libraries: %v", good, len(libs), libs)
	}
}
