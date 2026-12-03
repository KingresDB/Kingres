// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build unix

package hostfacts

import (
	"os"
	"syscall"
)

// osStat gives the owner and the mode of a file without following a link out of the place: a link is judged as the link it is.
func osStat(path string) (FileInfo, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return FileInfo{}, err
	}
	fi := FileInfo{Size: st.Size(), Mode: st.Mode(), IsDir: st.IsDir(), UID: -1, GID: -1}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		fi.UID, fi.GID = int(sys.Uid), int(sys.Gid)
	}
	return fi, nil
}
