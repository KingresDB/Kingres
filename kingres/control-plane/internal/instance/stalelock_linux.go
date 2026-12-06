// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// defaultProcView reads /proc.
type defaultProcView struct{}

func (defaultProcView) Info(pid int) (procInfo, error) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		return procInfo{}, err
	}
	dir := "/proc/" + strconv.Itoa(pid)
	stat, err := os.ReadFile(dir + "/stat") //nolint:gosec // a fixed prefix and a number
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return procInfo{}, nil
		}
		return procInfo{}, err
	}
	s := string(stat)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return procInfo{}, errors.New("unreadable stat of process " + strconv.Itoa(pid))
	}
	f := strings.Fields(s[i+1:]) // f[0] is the state (field 3)
	if len(f) < 1 {
		return procInfo{}, errors.New("short stat of process " + strconv.Itoa(pid))
	}
	info := procInfo{Alive: true, Zombie: f[0] == "Z" || f[0] == "X"}
	if exe, err := os.Readlink(dir + "/exe"); err == nil {
		info.Exe = exe
	}
	if cmd, err := os.ReadFile(dir + "/cmdline"); err == nil { //nolint:gosec // a fixed prefix and a number
		info.Cmdline = strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))
	}
	return info, nil
}

// SameCwd compares the working directory of the process with dir by device and inode (os.SameFile); both must be possible to stat.
func (defaultProcView) SameCwd(pid int, dir string) (same, known bool) {
	a, err := os.Stat("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		return false, false
	}
	b, err := os.Stat(dir)
	if err != nil {
		return false, false
	}
	return os.SameFile(a, b), true
}

// defaultShmView reads /proc/sysvipc/shm of the IPC namespace of this process.
type defaultShmView struct{}

func (defaultShmView) Attached(key, id uint64) (bool, error) {
	b, err := os.ReadFile("/proc/sysvipc/shm")
	if err != nil {
		return false, err
	}
	return shmAttached(string(b), key, id), nil
}

// shmAttached reads the table of /proc/sysvipc/shm.
func shmAttached(table string, key, id uint64) bool {
	// key shmid perms size cpid lpid nattch uid gid cuid cgid atime dtime ctime ...; the first line is the header.
	for _, line := range strings.Split(table, "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 7 {
			continue
		}
		k, e1 := strconv.ParseInt(f[0], 10, 64)
		i, e2 := strconv.ParseUint(f[1], 10, 64)
		n, e3 := strconv.ParseUint(f[6], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		if i == id && uint32(k) == uint32(key) { //nolint:gosec // the key is a 32 bit value, printed signed
			return n > 0
		}
	}
	return false
}
