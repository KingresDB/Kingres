// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"path/filepath"
	"strings"
)

// HelperDirName is the directory below the data directory where kingresd and kingres-backup keep the state of one server: the file of each instance
// (instances/<id>.json), the log of the helper, the sealed credentials, the key of the server and the local alarm.
const HelperDirName = "backup"

// OverlapsHelperDir says whether a repository directory is, lies below, or contains <dataDir>/backup. Such a repository shares its files with the state of the
// server: when it is a share that every server mounts, every server writes its own instances/<id>.json into the same place, and an instance id is only unique on
// its server, so the file of one server is replaced by the file of another and the archive of a group goes into the lineage of another group.
//
// The comparison is made on the paths as given and on the paths with their symbolic links resolved (for a directory that does not exist yet, the links of its
// nearest existing ancestor): a link below the data directory that leads into <dataDir>/backup, or a data directory that is itself reached by a link, does not
// hide the overlap.
func OverlapsHelperDir(dataDir, dir string) bool {
	helper := filepath.Join(filepath.Clean(dataDir), HelperDirName)
	d := filepath.Clean(dir)
	if pathWithin(helper, d) || pathWithin(d, helper) {
		return true
	}
	rh, rd := resolveNearest(helper), resolveNearest(d)
	return pathWithin(rh, rd) || pathWithin(rd, rh)
}

// resolveNearest resolves the symbolic links of path; when the end of the path does not exist, the nearest existing ancestor is resolved and the rest is
// appended as it is. A path that cannot be resolved at all is returned cleaned.
func resolveNearest(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for p := path; ; {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return path
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// pathWithin says whether child is parent or lies below it.
func pathWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
