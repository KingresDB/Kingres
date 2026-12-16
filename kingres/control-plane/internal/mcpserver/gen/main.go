// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command gen writes internal/mcpserver/catalog.json.gz, the catalog of the REST
// operations that the MCP server describes to an agent, from the contract. Run it
// with "go generate ./internal/mcpserver".
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/mcpcatalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/spec"
)

func main() {
	specPath := flag.String("spec", "", "path of openapi.yaml")
	out := flag.String("out", "catalog.json.gz", "output file")
	flag.Parse()
	if err := run(*specPath, *out); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run(specPath, out string) error {
	if specPath == "" {
		return fmt.Errorf("-spec is required")
	}
	doc, err := spec.Load(specPath)
	if err != nil {
		return err
	}
	b, err := mcpcatalog.Build(doc.Raw)
	if err != nil {
		return err
	}
	// A generated file is meant to be world-readable.
	if err := os.WriteFile(out, b, 0o644); err != nil { //nolint:gosec
		return fmt.Errorf("writing %s: %w", out, err)
	}
	return nil
}
