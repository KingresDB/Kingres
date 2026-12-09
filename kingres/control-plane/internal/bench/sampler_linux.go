// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package bench

import (
	"fmt"
	"os"
	"syscall"
)

// RealStatfs is the statfs of the machine. Free is what an unprivileged
// process can use (Bavail), which is what a run can actually write.
func RealStatfs(path string) (free, total int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := int64(st.Bsize)
	return int64(st.Bavail) * bs, int64(st.Blocks) * bs, nil
}

// RealBlockWritten returns the bytes written so far to the block device of the
// file system that holds path (the sectors written of /sys/dev/block/M:N/stat,
// 512 bytes each) and the device's identity. For the budget file system, a
// file mounted through a loop device, this is what the run wrote into it.
func RealBlockWritten(path string) (written int64, identity uint64, err error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, 0, err
	}
	dev := uint64(st.Dev)
	major := ((dev >> 8) & 0xfff) | ((dev >> 32) & ^uint64(0xfff))
	minor := (dev & 0xff) | ((dev >> 12) & ^uint64(0xff))
	b, err := os.ReadFile(fmt.Sprintf("/sys/dev/block/%d:%d/stat", major, minor))
	if err != nil {
		return 0, 0, err
	}
	w, err := ParseBlockStatWritten(string(b))
	return w, dev, err
}
