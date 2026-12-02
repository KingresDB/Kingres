// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// liveGate is the gate of the switch liveTransfer.enabled: the one that was set, or the one that counts the transfers in the system
// database and finds no shared credential store (so the feature cannot be switched on until one exists).
func (o *Ops) liveGate() livetransfer.Gate {
	if o.LiveGate != nil {
		return o.LiveGate
	}
	return livetransfer.RecordsGate{Records: livetransfer.Records{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error {
		return o.asService(ctx, sysdb.Database, f)
	}}}
}
