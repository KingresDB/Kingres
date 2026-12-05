// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package repo

import (
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

var fsTypeNames = map[int64]string{
	0xEF53:     "ext4", // ext2, ext3 and ext4 share the magic
	0x58465342: "xfs",
	0x9123683E: "btrfs",
	0x6969:     "nfs",
	0x01021994: "tmpfs",
	0x794c7630: "overlay",
	0x2fc12fc1: "zfs",
	0x65735546: "fuse",
	0xFF534D42: "cifs",
	0x73757245: "coda",
}

// StatFS reads the file system that holds path.
func StatFS(path string) (FSInfo, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return FSInfo{}, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return FSInfo{}, err
	}
	info := FSInfo{Magic: int64(st.Type), TotalBytes: st.Blocks * uint64(st.Bsize), FreeBytes: st.Bavail * uint64(st.Bsize)}
	info.Type = fsTypeNames[info.Magic]
	if info.Type == "" {
		info.Type = "unknown"
	}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		info.Dev = uint64(sys.Dev)
	}
	return info, nil
}

// IsMountPoint says whether path is the root of a mounted file system: its device differs from the device of its parent.
func IsMountPoint(path string) (bool, error) {
	a, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	b, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	sa, ok1 := a.Sys().(*syscall.Stat_t)
	sb, ok2 := b.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return false, nil
	}
	return sa.Dev != sb.Dev, nil
}

func openMountinfo() (*os.File, error) { return os.Open("/proc/self/mountinfo") }

// syncFS flushes the whole file system that holds dir.
func syncFS(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Syncfs(int(f.Fd()))
}
