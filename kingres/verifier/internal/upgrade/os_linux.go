// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package upgrade

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// OwnerRootOnly refuses a file or directory that is not owned by root or that group or others can write.
func OwnerRootOnly(fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("the owner cannot be read")
	}
	if st.Uid != 0 {
		return fmt.Errorf("it is owned by uid %d, not by root", st.Uid)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("its mode %o lets group or others write", fi.Mode().Perm())
	}
	return nil
}

// ServiceUID is the uid of the service user "kingres", read from the user database when it is asked for.
func ServiceUID() (int, error) {
	u, err := user.Lookup("kingres")
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(u.Uid)
	if err != nil || n <= 0 {
		return 0, errors.New("the service user has no usable uid")
	}
	return n, nil
}

// LockDir takes the exclusive lock of the helper, dir/lock, without waiting.
func LockDir(dir string) (func(), error) { return LockFile(dir, "lock") }

// LockFile takes an exclusive lock on dir/name without waiting; the file is made when it is missing. ErrBusy when another holder has it.
func LockFile(dir, name string) (func(), error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

// FreeBytes is the space that an unprivileged writer would have on the file system of dir (the blocks reserved for root are not counted).
func FreeBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// ProcStart reads the start time of a process (field 22 of /proc/<pid>/stat, in clock ticks since the boot), the part of its identity that a process that
// reuses the id does not share. It is empty when the process is gone or the file cannot be read.
func ProcStart(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')') // the name of the process is between brackets and may hold blanks
	if i < 0 {
		return ""
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return ""
	}
	return f[19] // field 22 of the line: 3 is the first after the name
}

// ProcessAlive says whether the process with this id exists and, when a start time is given, started at that time: the id of a process that died may
// belong to another one now. A process of another user exists too (EPERM).
func ProcessAlive(pid int, start string) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return start == "" || ProcStart(pid) == start
}

// openNoFollow opens a file for reading without following a link at the last component and without blocking on a pipe.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
