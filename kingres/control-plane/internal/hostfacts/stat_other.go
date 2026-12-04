// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !unix

package hostfacts

import "os"

// osStat on a system without owners: the owner is unknown (-1), so a keytab is never judged ok there. kingresd runs on Linux; this keeps the package
// buildable.
func osStat(path string) (FileInfo, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return FileInfo{}, err
	}
	return FileInfo{Size: st.Size(), Mode: st.Mode(), IsDir: st.IsDir(), UID: -1, GID: -1}, nil
}
