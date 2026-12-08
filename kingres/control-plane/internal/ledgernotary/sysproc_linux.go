// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"os/exec"
	"syscall"
)

// confine makes the child die with kingresd: a kingresd that is killed (SIGKILL, the OOM killer) leaves no validator running with nobody to
// watch it or to start it again behind a new one on the same ports (review L3).
func confine(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
