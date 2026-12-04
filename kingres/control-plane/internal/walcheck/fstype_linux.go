// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package walcheck

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// FsTypeOf names the file system type of a path (the names of the allowlist, or the magic number in hexadecimal).
func FsTypeOf(p string) (string, error) {
	var fs unix.Statfs_t
	if err := unix.Statfs(p, &fs); err != nil {
		return "", err
	}
	if t := fsTypes[int64(fs.Type)]; t != "" {
		return t, nil
	}
	return fmt.Sprintf("0x%x", uint64(fs.Type)), nil
}
