// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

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
	if testRegistry(log) != nil {
		t.Fatal("no variable, no hook")
	}
	t.Setenv(testPreloadLibraryEnv, "Bad Name")
	if testRegistry(log) != nil {
		t.Fatal("an invalid name is ignored")
	}
	t.Setenv(testPreloadLibraryEnv, "auto_explain")
	r := testRegistry(log)
	if r == nil {
		t.Fatal("the hook did not make a registry")
	}
	if libs := r.PreloadLibraries(); len(libs) != 2 || libs[1] != "auto_explain" {
		t.Errorf("libraries %v", libs)
	}
}
