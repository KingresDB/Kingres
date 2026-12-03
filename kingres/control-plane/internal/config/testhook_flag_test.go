// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package config

import (
	"io"
	"testing"
)

// In the build of the cluster tests the flag exists and reaches the config.
func TestTheTestBuildAcceptsTheTestVersion(t *testing.T) {
	cfg, err := Load([]string{"-test-version", "0.3.0"}, func(string) (string, bool) { return "", false }, io.Discard)
	if err != nil || cfg.TestVersion != "0.3.0" {
		t.Fatalf("%q %v", cfg.TestVersion, err)
	}
}
