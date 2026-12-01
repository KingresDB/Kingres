// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package archmon

import "time"

// HelperAges is not available on this platform: no helper is ever reported stuck.
func HelperAges(int, time.Time) []time.Duration { return nil }
