// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

import (
	"slices"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"
)

// A product build never talks to a test server, and its allowlist is the hosts of GitHub and nothing else.
func TestAProductBuildKeepsTheAllowlistOfGitHub(t *testing.T) {
	t.Setenv("KINGRES_TEST_GITHUB_API", "https://127.0.0.1:1")
	t.Setenv("KINGRES_TEST_GITHUB_CA", "/nonexistent")
	c := upgradeGitHub()
	if c.API != "" || c.Hosts != nil || c.AllowHTTP || c.AllowPrivate {
		t.Errorf("the client was changed by the environment: %+v", c)
	}
	want := []string{"api.github.com", "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"}
	if !slices.Equal(githubrel.DefaultHosts, want) || githubrel.APIBase != "https://api.github.com" {
		t.Errorf("the allowlist of the product is %v at %s", githubrel.DefaultHosts, githubrel.APIBase)
	}
}
