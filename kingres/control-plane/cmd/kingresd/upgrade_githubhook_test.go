// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// The build of the cluster tests reaches the test server when the environment names it, and only that host; without the environment it is the client of production.
func TestTheTestBuildReachesTheFakeGitHubOnlyWhenTheEnvironmentNamesIt(t *testing.T) {
	if c := upgradeGitHub(); c.API != "" || c.Hosts != nil {
		t.Errorf("without the environment: %+v", c)
	}
	r, err := upgradetest.NewRelease(upgradetest.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	g, err := upgradetest.NewFakeGitHub(t.TempDir(), r)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	t.Setenv("KINGRES_TEST_GITHUB_API", g.URL)
	t.Setenv("KINGRES_TEST_GITHUB_CA", g.CAFile)
	c := upgradeGitHub()
	if c.API != g.URL || len(c.Hosts) != 1 || c.Hosts[0] != "127.0.0.1" {
		t.Fatalf("with the environment: %+v", c)
	}
	rels, _, _, err := c.List(t.Context(), r.Spec.Major, "0.1.0", "")
	if err != nil || len(rels) != 1 {
		t.Errorf("%v %v", err, rels)
	}
	t.Setenv("KINGRES_TEST_GITHUB_CA", "/nonexistent")
	if c := upgradeGitHub(); c.API != "" {
		t.Errorf("a bad authority file must give the client of production: %+v", c)
	}
}
