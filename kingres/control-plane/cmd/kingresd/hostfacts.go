// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"os"
	"path/filepath"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/hostfacts"
)

// hostFactsOf is the reader of the package state of this server (phase 16): the build options and optional packages of the installation the instances run
// from, the keytab, the PAM service file and the LDAP TLS setting of the service.
func hostFactsOf(cfg config.Config) func() api.ServerPackageState {
	bin, _, _ := cluster.ResolveBinDir(cfg.PGBinDir)
	home, _ := os.UserHomeDir()
	// a backend runs with its data directory as the current directory, and OpenLDAP reads ldaprc from there
	dirs := func() []string {
		m, _ := filepath.Glob(filepath.Join(cfg.DataDir, cluster.InstancesDir, "*", "data"))
		return m
	}
	r := hostfacts.Reader{BinDir: bin, Home: home, Dirs: dirs}
	return r.Read
}
