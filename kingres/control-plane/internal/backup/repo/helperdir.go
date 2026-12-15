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
func OverlapsHelperDir(dataDir, dir string) bool {
	helper := filepath.Join(filepath.Clean(dataDir), HelperDirName)
	d := filepath.Clean(dir)
	return pathWithin(helper, d) || pathWithin(d, helper)
}

// pathWithin says whether child is parent or lies below it.
func pathWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
