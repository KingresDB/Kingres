// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package config

// The flag -test-version exists only in the build of the cluster tests (the tag kingres_testhooks, which a release is never built with): the cluster tests of the upgrade restart
// a server with it to stand for a server whose package was replaced by the one of the new release. The key of the config file and the environment variable are the same name.
func init() {
	settings = append(settings, setting{key: "test-version", env: "KINGRES_TEST_VERSION", usage: "the version that this server reports (cluster tests only)",
		apply: str(func(c *Config) *string { return &c.TestVersion })})
}
