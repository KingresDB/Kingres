// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package serverinfo

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// MemoryLimit returns the memory limit of the cgroup of this process and of
// every ancestor, the smallest of them (design K21-C2: a pod-level limit with no
// container limit, nested v1 hierarchies, docker run -m). Values that mean "no
// limit" ("max", or a number at or above hostTotal) are ignored. ok is false
// when no cgroup file gives a limit. This is the one function that everything
// that asks how much memory a server has must use (the check exceeds_memory, the
// monitor, phase 20's calculator), through Resources.
func MemoryLimit(hostTotal int64) (limit int64, ok bool) {
	return memoryLimitAt("/proc/self/cgroup", "/sys/fs/cgroup", hostTotal)
}

// memoryLimitAt is MemoryLimit with the paths of the files, for the tests.
func memoryLimitAt(procCgroup, root string, hostTotal int64) (int64, bool) {
	b, err := os.ReadFile(procCgroup)
	if err != nil {
		return 0, false
	}
	best := int64(-1)
	consider := func(file string) {
		raw, err := os.ReadFile(file)
		if err != nil {
			return
		}
		s := strings.TrimSpace(string(raw))
		if s == "" || s == "max" {
			return
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil || v <= 0 || (hostTotal > 0 && v >= hostTotal) {
			return
		}
		if best < 0 || v < best {
			best = v
		}
	}
	for _, line := range strings.Split(string(b), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		path := filepath.Clean("/" + parts[2])
		switch {
		case parts[0] == "0" && parts[1] == "": // cgroup v2
			for p := path; ; p = filepath.Dir(p) {
				consider(filepath.Join(root, p, "memory.max"))
				if p == "/" {
					break
				}
			}
		case strings.Contains(","+parts[1]+",", ",memory,"): // cgroup v1
			for p := path; ; p = filepath.Dir(p) {
				consider(filepath.Join(root, "memory", p, "memory.limit_in_bytes"))
				consider(filepath.Join(root, p, "memory.limit_in_bytes"))
				if p == "/" {
					break
				}
			}
		}
	}
	if best < 0 {
		return 0, false
	}
	return best, true
}

// memoryUsed returns the memory in use of the cgroup of this process on cgroup
// v2: memory.current minus the inactive file cache (the cache is reclaimable
// before the kill). ok is false on cgroup v1 or when the files are missing; the
// caller then reports nothing and not an invented zero.
func memoryUsed() (int64, bool) { return memoryUsedAt("/proc/self/cgroup", "/sys/fs/cgroup") }

func memoryUsedAt(procCgroup, root string) (int64, bool) {
	b, err := os.ReadFile(procCgroup)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 || parts[0] != "0" || parts[1] != "" {
			continue
		}
		dir := filepath.Join(root, filepath.Clean("/"+parts[2]))
		raw, err := os.ReadFile(filepath.Join(dir, "memory.current"))
		if err != nil {
			return 0, false
		}
		cur, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil || cur < 0 {
			return 0, false
		}
		if st, err := os.ReadFile(filepath.Join(dir, "memory.stat")); err == nil {
			for _, l := range strings.Split(string(st), "\n") {
				if f := strings.Fields(l); len(f) == 2 && f[0] == "inactive_file" {
					if v, err := strconv.ParseInt(f[1], 10, 64); err == nil && v <= cur {
						cur -= v
					}
				}
			}
		}
		return cur, true
	}
	return 0, false
}
