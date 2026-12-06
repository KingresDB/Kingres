// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package secretstore

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// linkNoReplace makes tmp visible as dst without replacing a file that exists (os.ErrExist then) and removes tmp on success.
func linkNoReplace(tmp, dst string) error {
	if err := os.Link(tmp, dst); err != nil {
		if errors.Is(err, os.ErrExist) {
			return os.ErrExist
		}
		return err
	}
	return os.Remove(tmp)
}

// checkExternalKeyFile accepts the key file of the external provider when it is a regular file that only the service user can read and write (0600), or a file of
// root with mode up to 0640 and the group of the service (what systemd credentials and a mounted Secret look like). A wider file is refused.
func checkExternalKeyFile(p string) error {
	info, err := os.Stat(p)
	if err != nil {
		return errors.New("the key file does not exist or cannot be read")
	}
	if !info.Mode().IsRegular() {
		return errors.New("the key file is not a regular file")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	perm := info.Mode().Perm()
	switch {
	case int(st.Uid) == os.Geteuid() && perm&0o077 == 0:
		return nil
	case st.Uid == 0 && perm&^0o640 == 0 && int(st.Gid) == os.Getegid():
		return nil
	}
	return fmt.Errorf("the key file must be mode 0600 and owned by the service user (or a root file of mode 0640 in the group of the service); it is mode %04o", perm)
}

// ownedByService reports whether the file belongs to the user this process runs as.
func ownedByService(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(st.Uid) == os.Geteuid()
}
