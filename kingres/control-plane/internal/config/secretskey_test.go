// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The setting secrets.keyFile (Q1 B of the credential store, ADR 0067): the root key of the secrets store comes from a file that the administrator provides. It is read
// from the config file only, because a path in an environment variable or on a command line is visible to every process of the host; the default is empty, which
// means the file that the server makes itself.
func TestSecretsKeyFileIsEmptyByDefaultAndFromTheConfigFileOnly(t *testing.T) {
	cfg, err := Load(nil, envOf(nil), &bytes.Buffer{})
	if err != nil || cfg.SecretsKeyFile != "" {
		t.Fatalf("default: %q %v", cfg.SecretsKeyFile, err)
	}
	file := filepath.Join(t.TempDir(), "c.json")
	key := filepath.Join(t.TempDir(), "k")
	if err := os.WriteFile(file, []byte(`{"secrets-key-file": "`+filepath.ToSlash(key)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load([]string{"-config", file}, envOf(nil), &bytes.Buffer{})
	if err != nil || filepath.ToSlash(cfg.SecretsKeyFile) != filepath.ToSlash(key) {
		t.Fatalf("from the file: %q %v", cfg.SecretsKeyFile, err)
	}
	if _, err := Load(nil, envOf(map[string]string{"KINGRES_SECRETS_KEY_FILE": "/x/y"}), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "config file only") {
		t.Fatalf("the environment outside Kubernetes: %v", err)
	}
	// with orchestrator kubernetes the environment names the file of a mounted Secret (ADR 0086, decision 6)
	cfgK, err := Load(nil, envOf(map[string]string{"KINGRES_ORCHESTRATOR": "kubernetes", "KINGRES_SECRETS_KEY_FILE": "/etc/kingres/secrets/key"}), &bytes.Buffer{})
	if err != nil || cfgK.SecretsKeyFile != "/etc/kingres/secrets/key" {
		t.Fatalf("the environment on Kubernetes: %q %v", cfgK.SecretsKeyFile, err)
	}
	if _, err := Load(nil, envOf(map[string]string{"KINGRES_ORCHESTRATOR": "kubernetes", "KINGRES_SECRETS_KEY_FILE": "relative/key"}), &bytes.Buffer{}); err == nil {
		t.Fatal("a relative path was accepted")
	}
	if _, err := Load([]string{"-secrets-key-file", "/x/y"}, envOf(nil), &bytes.Buffer{}); err == nil {
		t.Fatal("a flag was accepted")
	}
	var out bytes.Buffer
	_, _ = Load([]string{"-help"}, envOf(nil), &out)
	if strings.Contains(out.String(), "secrets-key-file") {
		t.Error("the help lists a flag that does not exist")
	}
}

func TestSecretsKeyFileMustBeAnAbsolutePath(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.json")
	for _, bad := range []string{"relative/key", "./key", "key"} {
		_ = os.WriteFile(file, []byte(`{"secrets-key-file": "`+bad+`"}`), 0o600)
		if _, err := Load([]string{"-config", file}, envOf(nil), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "secrets-key-file") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestSecretsKeyFileEnvironmentOverrideIsReported(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(file, []byte(`{"secrets-key-file": "/etc/a/key"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load([]string{"-config", file}, envOf(map[string]string{"KINGRES_ORCHESTRATOR": "kubernetes", "KINGRES_SECRETS_KEY_FILE": "/etc/b/key"}), &bytes.Buffer{})
	if err != nil || cfg.SecretsKeyFile != "/etc/b/key" || cfg.SecretsKeyFileOverridden != "/etc/a/key" {
		t.Fatalf("%q %q %v", cfg.SecretsKeyFile, cfg.SecretsKeyFileOverridden, err)
	}
}
