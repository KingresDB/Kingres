// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-cli is the command-line client of the KingresDB REST API: it
// signs in, shows the cluster and starts and follows the long operations. It
// calls only the REST API of kingresd; the commands are in internal/cli.
package main

import (
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cli"
)

// version and commit are set by the build (-ldflags "-X main.version=...").
var (
	version = "dev"
	commit  = ""
)

func main() {
	cli.Version = version
	if commit != "" {
		cli.Version += " (" + commit + ")"
	}
	os.Exit(cli.RunProcess(os.Args[1:]))
}
