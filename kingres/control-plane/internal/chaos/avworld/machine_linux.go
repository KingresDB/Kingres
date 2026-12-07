// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package avworld

import (
	"os"
	"syscall"
)

func fallocate(f *os.File, n int64) error { return syscall.Fallocate(int(f.Fd()), 0, 0, n) }
func abortProcess(pid int) error          { return syscall.Kill(pid, syscall.SIGABRT) }
