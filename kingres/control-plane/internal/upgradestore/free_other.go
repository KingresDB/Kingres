// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package upgradestore

// FreeBytes cannot be read on this platform (the upgrade runs on Linux only); the reserve is not checked.
func FreeBytes(string) (int64, bool) { return 0, false }
