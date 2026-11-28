// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"log/slog"
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

// testPreloadLibraryEnv names a library of the installation (auto_explain, for one) that the cluster tests add to the registry as an entry that needs preload, so that the
// whole path of a change of the preload list (the check on every server, the write, the restarts in their order, the rollback) runs on a cluster: the registry that is
// shipped has no library that is outside the fixed head. It is a test hook like KINGRES_LEDGER_MISSING_FOR: it adds one entry and nothing else, and the entry is
// refused by the same validation as the shipped file.
const testPreloadLibraryEnv = "KINGRES_TEST_PRELOAD_LIBRARY"

// testRegistry returns the registry with the entry of the hook, or nil (the shipped registry) when the variable is not set or names something invalid.
func testRegistry(log *slog.Logger) *extregistry.Registry {
	lib := os.Getenv(testPreloadLibraryEnv)
	if lib == "" {
		return nil
	}
	major := []extregistry.MajorVersions{{Major: 18, Versions: []string{"1.0"}, Default: "1.0"}, {Major: 19, Versions: []string{"1.0"}, Default: "1.0"}}
	r, err := extregistry.Default().With(extregistry.Entry{
		Name: lib, Summary: "A library of the installation that the tests preload.", Status: extregistry.StatusSupported, Placement: extregistry.PlacementPerNode,
		Classes: []string{"preload", "hooks"}, Versions: major, Preload: []string{lib}, PreloadRank: 90, Bundled: true, Contrib: true, TestedVersion: "1.0",
	})
	if err != nil {
		log.Warn("the test hook of the preload library is ignored", "library", lib, "error", err.Error())
		return nil
	}
	log.Warn("TEST HOOK: the registry has an extra library that needs preload", "library", lib)
	return r
}
