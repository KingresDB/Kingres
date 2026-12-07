// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package secretstore

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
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

// readExternalKeyFile reads the key file of the external provider through one file descriptor: the path is resolved (a mounted Secret is a symbolic link to a
// versioned file), the target is opened without following a link, and the mode, the owner and the type are checked on the descriptor that is read, so nothing can be
// swapped between the check and the read. The file must be a regular file that only the service user can read and write (0600), or a file of root with mode up to
// 0640 in the group of the service (what systemd credentials look like). It is read up to 64 KiB.
func readExternalKeyFile(p string) ([]byte, error) {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, errors.New("the key file does not exist or cannot be read")
	}
	var f *os.File
	for try := 0; try < 3; try++ {
		// a mounted Secret swaps the link ..data while it is updated: the file that was resolved a moment ago may be gone; resolve and open again, twice
		f, err = os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // the path of the key provider
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
		if r2, e2 := filepath.EvalSymlinks(p); e2 == nil {
			real = r2
		}
	}
	if err != nil {
		return nil, errors.New("the key file cannot be opened")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("the key file is not a regular file")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	perm := info.Mode().Perm()
	if ok {
		switch {
		case int(st.Uid) == os.Geteuid() && perm&0o077 == 0:
		case st.Uid == 0 && perm&^0o640 == 0 && int(st.Gid) == os.Getegid():
		default:
			return nil, fmt.Errorf("the key file must be mode 0600 and owned by the service user, or a root file of mode 0640 whose group is the primary group of the service process (with Kubernetes: runAsGroup equal to fsGroup); it is mode %04o", perm)
		}
	}
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

// ownedByService reports whether the file belongs to the user this process runs as.
func ownedByService(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(st.Uid) == os.Geteuid()
}
