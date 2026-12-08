// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package avharness

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

const signalsSupported = true

func killProcess(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }
func stopProcess(pid int) error { return syscall.Kill(pid, syscall.SIGSTOP) }
func contProcess(pid int) error { return syscall.Kill(pid, syscall.SIGCONT) }

// descendants lists pid and every process below it, read from /proc.
func descendants(pid int) []int {
	children := map[int][]int{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return []int{pid}
	}
	for _, e := range entries {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(b)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(s[i+1:])
		if len(f) < 2 {
			continue
		}
		pp, err := strconv.Atoi(f[1])
		if err != nil {
			continue
		}
		children[pp] = append(children[pp], p)
	}
	out := []int{pid}
	for i := 0; i < len(out); i++ {
		out = append(out, children[out[i]]...)
	}
	return out
}
