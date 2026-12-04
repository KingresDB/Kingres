// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import "syscall"

func setUmask(m int) int { return syscall.Umask(m) }
