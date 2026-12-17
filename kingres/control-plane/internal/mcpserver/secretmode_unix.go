// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package mcpserver

import (
	"fmt"
	"os"
	"syscall"
)

// checkSecretMode refuses a secret file that other users may read or write, that another user owns, or that lies in a
// directory other users may write in (they could plant a file of the same name and mode 0600, and the agent would then
// send their value as a password). The directory is checked as it is; the directories above it are not.
func checkSecretMode(dir string, st os.FileInfo) error {
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("the file may be read or written by other users (mode %04o); make it 0600", st.Mode().Perm())
	}
	uid := os.Geteuid()
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != uid {
		return fmt.Errorf("the file belongs to another user; make it belong to the user that runs the MCP server")
	}
	ds, err := os.Stat(dir)
	if err != nil || !ds.IsDir() {
		return fmt.Errorf("the secret directory cannot be checked")
	}
	if ds.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("the secret directory may be written by other users (mode %04o); make it 0700", ds.Mode().Perm())
	}
	if sys, ok := ds.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != uid {
		return fmt.Errorf("the secret directory belongs to another user")
	}
	return nil
}

// checkSecretLinks refuses a file with more than one hard link: another name for it, in a place the person did not
// think of, may be one other users can write.
func checkSecretLinks(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot be read")
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys.Nlink > 1 {
		return fmt.Errorf("the file has more than one hard link; use a file with one name")
	}
	return nil
}
