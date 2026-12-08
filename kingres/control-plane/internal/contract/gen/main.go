// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command gen writes internal/contract/operations_gen.go from the OpenAPI
// contract and, with -gz, the gzip copy of the document that internal/apidoc embeds (served by kingresd, ADR 0071). Run it with "go generate ./internal/contract".
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/apidoc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/spec"
)

func main() {
	specPath := flag.String("spec", "", "path of openapi.yaml")
	out := flag.String("out", "operations_gen.go", "output file")
	gz := flag.String("gz", "", "also write the gzip copy of the document that internal/apidoc embeds")
	flag.Parse()
	if err := run(*specPath, *out, *gz); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run(specPath, out, gz string) error {
	if specPath == "" {
		return fmt.Errorf("-spec is required")
	}
	raw, err := os.ReadFile(specPath) //nolint:gosec // the path is a command-line argument of a build tool
	if err != nil {
		return fmt.Errorf("reading OpenAPI file: %w", err)
	}
	doc, err := spec.Parse(raw)
	if err != nil {
		return err
	}
	src, err := doc.OperationsGo()
	if err != nil {
		return err
	}
	// Generated source code is meant to be world-readable.
	if err := os.WriteFile(out, src, 0o644); err != nil { //nolint:gosec
		return fmt.Errorf("writing %s: %w", out, err)
	}
	if gz == "" {
		return nil
	}
	z, err := apidoc.Compress(raw)
	if err != nil {
		return err
	}
	if err := os.WriteFile(gz, z, 0o644); err != nil { //nolint:gosec
		return fmt.Errorf("writing %s: %w", gz, err)
	}
	return nil
}
