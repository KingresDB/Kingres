// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"os"
	"runtime"
)

// checkSecretFileMode refuses a file of a secret whose mode is wider than 0600: a bind password in a file that others can read is a leak by itself (phase 16,
// design 4.3a A.8). The standard input has no mode and is not checked, and neither are systems whose files have no unix modes.
func checkSecretFileMode(path string) error {
	if path == "" || path == "-" || runtime.GOOS == "windows" {
		return nil
	}
	st, err := os.Stat(path) //nolint:gosec // the operator names the file
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return usagef("the file %s has the mode %04o: a file with a password must not be readable by others (chmod 600 %s)", path, st.Mode().Perm(), path)
	}
	return nil
}
