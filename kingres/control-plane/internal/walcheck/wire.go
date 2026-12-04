// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package walcheck

import "github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"

// ResponseOf is the answer of POST /wal/check for a result.
func ResponseOf(r Result, need int64) wire.WalCheckResponse {
	out := wire.WalCheckResponse{OK: r.OK(), Reasons: []wire.WalReason{}, Warnings: []wire.WalReason{}, Mounted: r.MountPoint != "",
		MountSource: r.MountSource, MountPoint: r.MountPoint, FilesystemType: r.FsType, FreeBytes: r.FreeBytes, NeededBytes: need}
	for _, f := range r.Findings {
		w := wire.WalReason{Code: f.Code, Text: f.Text}
		if f.Severity == "error" {
			out.Reasons = append(out.Reasons, w)
		} else {
			out.Warnings = append(out.Warnings, w)
		}
		if f.Code == SameDeviceAsData {
			out.SameDevice = true
		}
	}
	return out
}
