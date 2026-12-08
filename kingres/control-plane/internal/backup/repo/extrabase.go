// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"path/filepath"
	"strings"
	"sync"
)

// The service writes a directory repository only below its own data directory (design 8.3). The cluster tests start several servers on one machine, each with a data
// directory of its own, so no path lies below all of them. A test build of kingresd (the tag kingres_testhooks) therefore registers one more base with AllowExtraBase;
// the product never calls it, and a build without the tag has no code that does.
var (
	extraMu    sync.Mutex
	extraBases []string
)

// AllowExtraBase adds a directory below which a repository is also allowed (cluster tests only).
func AllowExtraBase(dir string) {
	if dir == "" {
		return
	}
	if r, err := filepath.EvalSymlinks(filepath.Clean(dir)); err == nil {
		dir = r
	}
	extraMu.Lock()
	extraBases = append(extraBases, filepath.Clean(dir))
	extraMu.Unlock()
}

// UnderExtraBase says whether the path, with its symbolic links resolved when it exists, lies below a base added with AllowExtraBase.
func UnderExtraBase(path string) bool {
	extraMu.Lock()
	defer extraMu.Unlock()
	if len(extraBases) == 0 {
		return false
	}
	p := filepath.Clean(path)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	for _, b := range extraBases {
		rel, err := filepath.Rel(b, p)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
