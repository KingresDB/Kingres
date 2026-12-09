// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package bench

import "errors"

// RealStatfs exists only on Linux: a run on the developer machine happens
// inside WSL. On another system the watcher cannot see, and a watcher that
// cannot see stops the run.
func RealStatfs(path string) (free, total int64, err error) {
	return 0, 0, errors.New("statfs is available only on linux")
}

// RealBlockWritten exists only on Linux.
func RealBlockWritten(path string) (written int64, identity uint64, err error) {
	return 0, 0, errors.New("block device statistics are available only on linux")
}
