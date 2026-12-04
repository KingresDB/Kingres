// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package walcheck

import "errors"

// FsTypeOf is only known on Linux; the WAL root exists only there.
func FsTypeOf(string) (string, error) {
	return "", errors.New("walcheck: the file system type is read on Linux only")
}
