// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package mcpserver

import (
	"fmt"
	"os"
)

// checkSecretMode refuses a secret file that other users may read or write.
func checkSecretMode(st os.FileInfo) error {
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("the file may be read or written by other users (mode %04o); make it 0600", st.Mode().Perm())
	}
	return nil
}
