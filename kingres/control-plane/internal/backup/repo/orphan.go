// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// OrphanSidecars returns the sidecar files below prefix of the directory repository at root whose object is not there: what a crash of a writer leaves, or a move of an
// object by hand that left the sidecar behind.
func OrphanSidecars(root, prefix string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(prefix)), func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), MetaSuffix) || strings.HasPrefix(e.Name(), TempPrefix) {
			return nil
		}
		if _, serr := os.Lstat(strings.TrimSuffix(p, MetaSuffix)); errors.Is(serr, fs.ErrNotExist) {
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return rerr
			}
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out, err
}
