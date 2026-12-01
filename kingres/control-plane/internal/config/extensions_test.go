// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The escape hatch for extensions that the registry does not list (phase 15, provisional) is off by default and comes from the config file only.
func TestExtensionsAllowUnlistedIsOffByDefault(t *testing.T) {
	cfg, err := Load(nil, envOf(nil), &bytes.Buffer{})
	if err != nil || cfg.ExtensionsAllowUnlisted {
		t.Fatalf("default: %v %v", cfg.ExtensionsAllowUnlisted, err)
	}
}

func TestExtensionsAllowUnlistedComesFromTheConfigFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.json")
	for body, want := range map[string]bool{`{"extensions-allow-unlisted": true}`: true, `{"extensions-allow-unlisted": "true"}`: true, `{"extensions-allow-unlisted": false}`: false} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load([]string{"-config", file}, envOf(nil), &bytes.Buffer{})
		if err != nil || cfg.ExtensionsAllowUnlisted != want {
			t.Errorf("%s: %v %v", body, cfg.ExtensionsAllowUnlisted, err)
		}
	}
	if err := os.WriteFile(file, []byte(`{"extensions-allow-unlisted": "maybe"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load([]string{"-config", file}, envOf(nil), &bytes.Buffer{}); err == nil {
		t.Error("a value that is not a boolean was accepted")
	}
}

func TestExtensionsAllowUnlistedIsNotReadFromTheEnvironmentOrAFlag(t *testing.T) {
	_, err := Load(nil, envOf(map[string]string{"KINGRES_EXTENSIONS_ALLOW_UNLISTED": "true"}), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "config file only") {
		t.Fatalf("the environment: %v", err)
	}
	if _, err := Load([]string{"-extensions-allow-unlisted", "true"}, envOf(nil), &bytes.Buffer{}); err == nil {
		t.Fatal("a flag was accepted")
	}
	var out bytes.Buffer
	_, _ = Load([]string{"-help"}, envOf(nil), &out)
	if strings.Contains(out.String(), "extensions-allow-unlisted") {
		t.Error("the help lists a flag that does not exist")
	}
	// An empty variable is no setting.
	if _, err := Load(nil, envOf(map[string]string{"KINGRES_EXTENSIONS_ALLOW_UNLISTED": ""}), &bytes.Buffer{}); err != nil {
		t.Errorf("an empty variable: %v", err)
	}
}
