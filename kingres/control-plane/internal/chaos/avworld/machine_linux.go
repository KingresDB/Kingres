// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package avworld

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func fallocate(f *os.File, n int64) error { return syscall.Fallocate(int(f.Fd()), 0, 0, n) }
func abortProcess(pid int) error          { return syscall.Kill(pid, syscall.SIGABRT) }

// checkBenchOwner refuses a bench directory, or the budget script in it, that
// is not owned by the user running this process or that anyone else can write:
// the script is run as root by the mount step.
func checkBenchOwner(dir string) error {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	for _, p := range []string{real, filepath.Join(real, "rig", "budget-fs.sh")} {
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != os.Geteuid() {
			return fmt.Errorf("%s is not owned by the user running the harness", p)
		}
		if fi.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s can be written by others (mode %o)", p, fi.Mode().Perm())
		}
	}
	return nil
}
