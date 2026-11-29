// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build !kingres_testhooks

package main

import (
	"io"
	"log/slog"
	"testing"
)

// A binary built without the tag has no hook: the variable changes nothing.
func TestTheTestHookIsNotInAReleaseBuild(t *testing.T) {
	t.Setenv("KINGRES_TEST_PRELOAD_LIBRARY", "auto_explain")
	if r, lib := testRegistry(slog.New(slog.NewTextHandler(io.Discard, nil))); r != nil || lib != "" {
		t.Fatal("the registry of a release build can be changed by the environment")
	}
}
