// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

// defaultProcView reads /proc.
type defaultProcView struct{}

// clockTicks is USER_HZ, the unit of the start time in /proc/<pid>/stat; it is 100 on every Linux architecture.
const clockTicks = 100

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
	f := strings.Fields(s[i+1:]) // f[0] is the state (field 3); the start time is field 22, f[19]
	if len(f) < 20 {
		return procInfo{}, errors.New("short stat of process " + strconv.Itoa(pid))
	}
	info := procInfo{Alive: true, Zombie: f[0] == "Z" || f[0] == "X"}
	if ticks, err := strconv.ParseInt(f[19], 10, 64); err == nil {
		if boot, ok := bootTime(); ok {
			info.Start = boot.Add(time.Duration(ticks) * time.Second / clockTicks)
		}
	}
	if cmd, err := os.ReadFile(dir + "/cmdline"); err == nil { //nolint:gosec // a fixed prefix and a number
		info.Cmdline = strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))
	}
	if cwd, err := os.Readlink(dir + "/cwd"); err == nil {
		info.Cwd = strings.TrimSuffix(cwd, " (deleted)")
	}
	return info, nil
}

// bootTime is btime of /proc/stat: the time the machine (not the container) booted.
func bootTime() (time.Time, bool) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return time.Unix(n, 0), err == nil && n > 0
		}
	}
	return time.Time{}, false
}
