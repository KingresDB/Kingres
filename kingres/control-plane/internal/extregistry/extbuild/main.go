// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const usage = `usage: extbuild <command> [flags]

  vars       -dir DIR -major N                 check the recipe of DIR and print its variables for the build script
  check      -dir DIR                          check the recipe, the source file and the NOTICE of DIR (every major)
  checksrc   -dir DIR -major N -file ARCHIVE   check a downloaded archive: SHA-256, commit, entries
  files      -dir STAGEDIR -name N -major N    list the files of a built extension with their SHA-256 (registry form)
  registry   -registry FILE -name N -digests F...   write the files of the entry N of the registry from the lists of "files"
  sbom       -dir DIR -major N ...             write the CycloneDX SBOM of a built extension
  abi        -pg-config PATH [-pins DIR]       print the ABI digests of an installation, and compare them with the pinned ones
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "extbuild:", err)
		os.Exit(1)
	}
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(s string) error { *m = append(*m, s); return nil }

func run(cmd string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "")
	major := fs.Int("major", 0, "")
	file := fs.String("file", "", "")
	name := fs.String("name", "", "")
	registry := fs.String("registry", "", "")
	pgConfig := fs.String("pg-config", "", "")
	pins := fs.String("pins", "", "")
	outFile := fs.String("out", "", "")
	cc := fs.String("cc", "gcc", "")
	stage := fs.String("stage", "", "")
	abiDigest := fs.String("abi", "", "")
	compiler := fs.String("compiler", "", "")
	pgVersion := fs.String("pg-version", "", "")
	epoch := fs.Int64("epoch", 0, "")
	unpinned := fs.Bool("unpinned", false, "")
	platform := fs.String("platform", "", "")
	var digests, needed multi
	fs.Var(&digests, "digests", "")
	fs.Var(&needed, "needed", "")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%s: %w\n%s", cmd, err, usage)
	}
	switch cmd {
	case "vars":
		s, r, err := LoadDir(*dir)
		if err != nil {
			return err
		}
		v, err := Vars(s, r, *major)
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, v)
		return err
	case "check":
		s, r, err := LoadDir(*dir)
		if err != nil {
			return err
		}
		for _, x := range s.Sources {
			for _, m := range x.Majors {
				if _, err := Vars(s, r, m); err != nil {
					return err
				}
			}
		}
		return nil
	case "checksrc":
		s, _, err := LoadDir(*dir)
		if err != nil {
			return err
		}
		src, ok := s.For(*major)
		if !ok {
			return fmt.Errorf("%s has no source for PostgreSQL %d", s.Name, *major)
		}
		return CheckArchive(*file, src)
	case "files":
		l, err := ListFiles(*dir, *name, *major, *platform)
		if err != nil {
			return err
		}
		_, err = io.WriteString(out, l.YAML())
		return err
	case "registry":
		return WriteRegistryFiles(*registry, *name, digests)
	case "sbom":
		s, r, err := LoadDir(*dir)
		if err != nil {
			return err
		}
		b, err := SBOM(s, r, *major, SBOMInput{Stage: *stage, ABI: *abiDigest, Compiler: *compiler, PGVersion: *pgVersion, Needed: needed, Epoch: *epoch, Unpinned: *unpinned})
		if err != nil {
			return err
		}
		if *outFile == "" {
			_, err = out.Write(b)
			return err
		}
		return os.WriteFile(*outFile, b, 0o644) //nolint:gosec // documentation file, world-readable
	case "abi":
		return ABICommand(out, *pgConfig, *cc, *pins)
	}
	return fmt.Errorf("unknown command %q\n%s", cmd, usage)
}
