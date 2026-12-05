// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !windows

package secretstore

// retryBusy runs the operation once: only Windows holds a file open after another process has seen it (see fsretry_windows.go).
func retryBusy(op func() error) error { return op() }
