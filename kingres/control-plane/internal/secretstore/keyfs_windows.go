// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build windows

package secretstore

import (
	"errors"
	"os"
	"syscall"
)

// linkNoReplace makes tmp visible as dst without replacing a file that exists (os.ErrExist then); tmp is moved on success. os.Rename replaces on Windows, so the
// move is MoveFile, which fails when the target exists.
func linkNoReplace(tmp, dst string) error {
	from, err := syscall.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	err = retryBusy(func() error { return syscall.MoveFile(from, to) })
	if errors.Is(err, syscall.ERROR_ALREADY_EXISTS) || errors.Is(err, syscall.ERROR_FILE_EXISTS) {
		return os.ErrExist
	}
	return err
}

// checkExternalKeyFile: the file modes of Windows say nothing the check could use; only the existence is checked there (kingresd runs on Linux).
func checkExternalKeyFile(p string) error {
	if info, err := os.Stat(p); err != nil || !info.Mode().IsRegular() {
		return errors.New("the key file does not exist or is not a regular file")
	}
	return nil
}

func ownedByService(os.FileInfo) bool { return true }
