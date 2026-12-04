// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package instance

import "os/exec"

// bindToParent does nothing where there is no parent-death signal (kingresd runs on Linux; see copyproc_linux.go).
func bindToParent(*exec.Cmd) (release func()) { return func() {} }
