// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package config

import (
	"io"
	"strings"
	"testing"
)

// A product build does not know the flag that stands for an upgraded server: it refuses it as an unknown flag, by the environment variable it is ignored, and in the config file
// it is an unknown key.
func TestAProductBuildRefusesTheTestVersion(t *testing.T) {
	_, err := Load([]string{"-test-version", "0.3.0"}, func(string) (string, bool) { return "", false }, io.Discard)
	if err == nil {
		t.Fatal("the flag -test-version was accepted by a product build")
	}
	cfg, err := Load(nil, func(k string) (string, bool) {
		if k == "KINGRES_TEST_VERSION" {
			return "0.3.0", true
		}
		return "", false
	}, io.Discard)
	if err != nil || cfg.TestVersion != "" {
		t.Errorf("the environment variable changed the version: %q %v", cfg.TestVersion, err)
	}
	for _, s := range settings {
		if strings.Contains(s.key, "test-version") {
			t.Errorf("the setting %s exists in a product build", s.key)
		}
	}
}
