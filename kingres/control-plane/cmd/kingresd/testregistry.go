// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"log/slog"
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

// testPreloadLibraryEnv names a library of the installation that the cluster tests add to the registry as an entry that needs preload, so that the whole path of a
// change of the preload list (the check on every server, the write, the restarts in their order, the rollback) runs on a cluster: the registry that is shipped has
// no library that is outside the fixed head. The hook exists only in a binary built with the tag kingres_testhooks (run-integration.ps1 builds the kingresd of the
// cluster tests that way; a release never does), the value is one of testPreloadLibraries, and while it is active the cluster says so (ExtTestHook: a warning in
// the log at every start and a reason of "unsupported" in the cluster overview).
const testPreloadLibraryEnv = "KINGRES_TEST_PRELOAD_LIBRARY"

// testPreloadLibraries are the libraries that the hook accepts: stock modules of the server that load without a setting and have no effect on the data.
var testPreloadLibraries = map[string]bool{"auto_explain": true, "pg_prewarm": true}

// testRegistry returns the registry with the entry of the hook and the library, or nil (the shipped registry) when the variable is not set or names something that
// the hook does not accept.
func testRegistry(log *slog.Logger) (*extregistry.Registry, string) {
	lib := os.Getenv(testPreloadLibraryEnv)
	if lib == "" {
		return nil, ""
	}
	if !testPreloadLibraries[lib] {
		log.Warn("the test hook of the preload library is ignored: the library is not one that it accepts", "library", lib)
		return nil, ""
	}
	major := []extregistry.MajorVersions{{Major: 18, Versions: []string{"1.0"}, Default: "1.0"}, {Major: 19, Versions: []string{"1.0"}, Default: "1.0"}}
	r, err := extregistry.Default().With(extregistry.Entry{
		Name: "kingres_test_" + lib, Summary: "A library of the installation that the tests preload.", Status: extregistry.StatusSupported, Placement: extregistry.PlacementPerNode,
		Classes: []string{"preload", "hooks"}, Versions: major, Preload: []string{lib}, PreloadRank: 90, Bundled: true, Contrib: true, TestedVersion: "1.0",
	})
	if err != nil {
		log.Warn("the test hook of the preload library is ignored", "library", lib, "error", err.Error())
		return nil, ""
	}
	log.Warn("TEST HOOK: the registry has an extra library that needs preload; this binary was built for the tests and is not for production", "library", lib)
	return r, lib
}
