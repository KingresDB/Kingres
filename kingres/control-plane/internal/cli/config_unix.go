// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package cli

import (
	"os"
)

// checkConfigAccess refuses a config file that other users can read or write: it holds a token.
func checkConfigAccess(path string, st os.FileInfo) error {
	if st.Mode().Perm()&0o077 != 0 {
		return exitf(ExitFailure, "the config file %s has mode %04o: it holds a token, so it must be 0600 (chmod 600 %s)", path, st.Mode().Perm(), path)
	}
	return nil
}

// protectConfigFile gives the file the mode 0600 (before anything is written to it).
func protectConfigFile(f *os.File) error { return f.Chmod(0o600) }
