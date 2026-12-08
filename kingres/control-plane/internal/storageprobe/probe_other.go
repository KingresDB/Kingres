// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package storageprobe

import (
	"context"
	"errors"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
)

// StatFS is not available on this platform.
func StatFS(dir string) (FS, error) {
	return FS{}, errors.New("storageprobe: not supported on this platform")
}

// Probe answers "unknown" on a platform that is not Linux.
func Probe(_ context.Context, _ string, _ int64) Result { return Result{Share: clonesnap.ShareUnknown} }

// CleanStale does nothing on this platform.
func CleanStale(_ string) int { return 0 }

// MemoryBytes is not known on this platform.
func MemoryBytes() int64 { return 0 }
