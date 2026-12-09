// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package upgradepeer

import (
	"errors"
	"io/fs"
	"os"
)

// OwnerRootNotWritable cannot tell the owner on this system and refuses (the image run exists on Linux only).
func OwnerRootNotWritable(fs.FileInfo) error {
	return errors.New("the owner cannot be checked on this system")
}

func openNoFollow(path string) (*os.File, error) { return os.Open(path) }
