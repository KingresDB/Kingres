// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradepeer

import (
	"errors"
	"io/fs"
	"syscall"
)

// OwnerRootNotWritable accepts a file or directory that root owns and that group and others cannot write.
func OwnerRootNotWritable(fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 {
		return errors.New("not owned by root")
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return errors.New("writable by group or others")
	}
	return nil
}
