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

// checkBenchOwner refuses a bench directory, or the files the mount step runs
// as root (rig/, rig/budget-fs.sh, rig/common.sh), that are not owned by the
// user running this process or that anyone else can write, and a parent of the
// bench directory that is group- or world-writable without the sticky bit
// (another user could replace the directory). It guards against OTHER users
// only; it cannot guard against the same user, who can always change what runs
// under his own sudo.
func checkBenchOwner(dir string) error {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	for _, p := range []string{real, filepath.Join(real, "rig"), filepath.Join(real, "rig", "budget-fs.sh"), filepath.Join(real, "rig", "common.sh")} {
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
	for p := filepath.Dir(real); ; p = filepath.Dir(p) {
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("the parent %s can be written by others and has no sticky bit", p)
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return nil
}
