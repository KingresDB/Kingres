// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package instance

import (
	"os/exec"
	"runtime"
	"syscall"
)

// bindToParent makes the program (pg_basebackup, the copy of a standby) a process group of its own and kills it when kingresd dies, so that a killed kingresd
// does not leave a copy that goes on writing into the directory the next try wants to remove. Pdeathsig follows the thread that started the program, not the
// process, so the caller keeps its goroutine on that thread until the program has ended (the returned function undoes it). It is used for the copy only: pg_ctl
// start must leave the postmaster running when kingresd ends.
func bindToParent(cmd *exec.Cmd) (release func()) {
	runtime.LockOSThread()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	return runtime.UnlockOSThread
}
