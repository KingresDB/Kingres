// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package kingres

import "github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"

func startBody() upgrade.StartBody {
	return upgrade.StartBody{Version: "0.4.1", ConfirmBackup: true, AcceptOutageGroups: []int64{2}, AcceptVisibilityGap: true, ApprovedBy: "kubectl-edit", ImageDigest: "sha256:" + string64()}
}
