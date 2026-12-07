// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectMajor(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	t.Setenv("KINGRES_PG_BIN", "")
	t.Setenv("KINGRESD_BIN", "")
	if err := selectMajor(18, env(map[string]string{})); err == nil || !strings.Contains(err.Error(), "KINGRESD_BIN") {
		t.Fatalf("the server binary has no default: %v", err)
	}
	if err := selectMajor(18, env(map[string]string{"KINGRESD_BIN": "/k/kingresd"})); err == nil || !strings.Contains(err.Error(), "KINGRES_PG18") {
		t.Fatalf("a major without its installation: %v", err)
	}
	if err := selectMajor(19, env(map[string]string{"KINGRESD_BIN": "/k/kingresd", "KINGRES_PG19": "/pg19", "KINGRES_PG18": "/pg18"})); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("KINGRES_PG_BIN"); got != filepath.Join("/pg19", "bin") {
		t.Fatalf("the major chooses its own installation: %q", got)
	}
	if os.Getenv("KINGRESD_BIN") != "/k/kingresd" {
		t.Fatal("KINGRESD_BIN is passed on")
	}
}

// main wires the cluster; the tests of the commands call run directly and keep the unwired state (see real_test.go).
func TestWireClusterSetsBoth(t *testing.T) {
	ow, ot := worldFor, trialFor
	defer func() { worldFor, trialFor = ow, ot }()
	wireCluster()
	if worldFor == nil || trialFor == nil {
		t.Fatal("both are wired")
	}
	m, err := trialFor("/campaign")
	if err != nil || m == nil {
		t.Fatalf("%v %v", m, err)
	}
}
