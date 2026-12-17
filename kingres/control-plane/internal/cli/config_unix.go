// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package cli

import (
	"os"
	"syscall"
)

// currentUID is the user the process runs as (a variable so that a test can be another user).
var currentUID = os.Getuid

// checkConfigAccess refuses a config file that other users can read or write: it holds a token.
// A file (or the target of a symlink) that another user owns is refused too; a file owned by root
// is accepted, as ssh does for its own files (root can read any file, and a container or a sudo
// session that uses the config of a user is a use of the file by the one who owns the machine).
func checkConfigAccess(path string, st os.FileInfo) error {
	if st.Mode().Perm()&0o077 != 0 {
		return exitf(ExitFailure, "the config file %s has mode %04o: it holds a token, so it must be 0600 (chmod 600 %s)", path, st.Mode().Perm(), path)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		link := false
		if li, err := os.Lstat(path); err == nil && li.Mode()&os.ModeSymlink != 0 {
			link = true
		}
		return checkConfigOwner(path, int(sys.Uid), currentUID(), link)
	}
	return nil
}

// checkConfigOwner accepts a file owned by the current user or by root.
func checkConfigOwner(path string, owner, self int, symlink bool) error {
	if owner == self || owner == 0 {
		return nil
	}
	what := "owned by another user"
	if symlink {
		what = "a symlink to a file owned by another user"
	}
	return exitf(ExitFailure, "the config file %s is %s (uid %d, you are uid %d): it holds a token, so it is refused; use a file of your own (--config or KINGRES_CONFIG) or chown it to you", path, what, owner, self)
}

// protectConfigFile gives the file the mode 0600 (before anything is written to it).
func protectConfigFile(f *os.File) error { return f.Chmod(0o600) }
