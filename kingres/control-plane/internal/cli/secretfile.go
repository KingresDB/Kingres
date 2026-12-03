// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"os"
	"runtime"
)

// checkSecretFileInfo refuses a file of a secret whose mode is wider than 0600 (a bind password in a file that others can read is a leak by itself, phase 16, design
// 4.3a A.8). The standard input has no mode and is not checked, and neither are systems whose files have no unix modes. The mode is read from the descriptor, so that the file that is read is the file that
// was checked.
func checkSecretFileInfo(f *os.File, path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	st, err := f.Stat()
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return usagef("the file %s has the mode %04o: a file with a password must not be readable by others (chmod 600 %s)", path, st.Mode().Perm(), path)
	}
	return nil
}
