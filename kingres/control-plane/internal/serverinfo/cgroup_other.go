// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package serverinfo

// MemoryLimit is not measured outside Linux.
func MemoryLimit(hostTotal int64) (int64, bool) { return 0, false }
