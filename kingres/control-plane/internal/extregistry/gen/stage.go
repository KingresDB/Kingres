// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

// CheckStage is the check that the package build makes of the extensions folder it is about to ship: for every bundled entry that is not a contrib
// extension, every file that the registry lists for the major is below stage/extensions/ (the "$extdir" of the installed layout is <prefix>/extensions)
// and has the digest of the registry. The answers are the entries that fail, one line each; none means that the staged tree is what the registry says.
// A file that is staged and that no entry lists is a problem too: only the files of the registry ship.
func CheckStage(f extregistry.File, stage string, major int) []string {
	return CheckStagePlatform(f, stage, major, extregistry.DefaultPlatform)
}

// CheckStagePlatform is CheckStage for the digests of a platform.
func CheckStagePlatform(f extregistry.File, stage string, major int, platform string) []string {
	var problems []string
	dir := filepath.Join(stage, "extensions")
	listed := map[string]bool{}
	for _, e := range f.Entries {
		if !e.Bundled || e.Contrib {
			continue
		}
		found := map[string]string{}
		for _, fl := range e.FilesForPlatform(major, platform) {
			p := fl.Path
			listed[strings.TrimPrefix(p, extregistry.ExtdirPrefix)] = true
			b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(p, extregistry.ExtdirPrefix)))) //nolint:gosec // a path of the registry below the staging directory
			if err != nil {
				continue
			}
			sum := sha256.Sum256(b)
			found[p] = hex.EncodeToString(sum[:])
		}
		if state, detail := e.CheckFilesPlatform(major, platform, found); state != extregistry.DigestMatch && state != extregistry.DigestNotApplicable {
			problems = append(problems, fmt.Sprintf("%s: %s: %s", e.Name, state, detail))
		}
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr == nil && !listed[filepath.ToSlash(rel)] {
			problems = append(problems, fmt.Sprintf("%s is staged and no entry of the registry lists it", filepath.ToSlash(rel)))
		}
		return nil
	})
	return problems
}
