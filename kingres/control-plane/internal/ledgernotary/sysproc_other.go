// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package ledgernotary

import "os/exec"

// confine does nothing where the system has no parent-death signal (the product runs on Linux; this keeps the package building elsewhere).
func confine(*exec.Cmd) {}
