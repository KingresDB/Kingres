// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFormUsageAndConfigErrors(t *testing.T) {
	var out bytes.Buffer
	if rc := runForm([]string{"--config", filepath.Join(t.TempDir(), "missing.json")}, &out); rc != 2 {
		t.Errorf("a missing config: %d", rc)
	}
	bad := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := runForm([]string{"--config", bad}, &out); rc != 2 {
		t.Errorf("an invalid config: %d", rc)
	}
	if rc := runForm([]string{"--nonsense"}, &out); rc != 2 {
		t.Errorf("a bad flag: %d", rc)
	}
	ok := filepath.Join(t.TempDir(), "ok.json")
	if err := os.WriteFile(ok, []byte(`{"namespace":"db","statefulSet":"kdb","servers":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	out.Reset()
	if rc := runForm([]string{"--config", ok}, &out); rc != 1 || !strings.Contains(out.String(), "not running in a cluster") {
		t.Errorf("outside a cluster: %d %q", rc, out.String())
	}
}
