// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// Warmup returns the part of Warm-up (phase 20) that lives in the system database of the control plane: its settings, its policies and its runs.
// It reads the settings at every call and keeps no copy of a switch (rule 1 of the design). It is only used on the manager leader: the
// REST operations of the phase are leader operations, a follower forwards them.
func (o *Ops) Warmup() *warmup.Core {
	o.warmupOnce.Do(func() {
		c := warmup.New(func(ctx context.Context, f func(tx pgx.Tx) error) error {
			return o.asService(ctx, sysdb.Database, f)
		})
		c.Service.OnChange = func(ctx context.Context, before, after warmup.Settings) {
			if h := o.OnWarmupChange; h != nil {
				h(ctx, before, after)
			}
		}
		o.warmupCore = c
	})
	return o.warmupCore
}

// WarmupServerKnown says whether the control plane knows a server (the per-server overrides are kept for known servers only).
func (o *Ops) WarmupServerKnown(ctx context.Context, serverID string) (bool, error) {
	known := false
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.server WHERE server_id = $1)`, serverID).Scan(&known)
	})
	return known, err
}

// UseWarmup replaces the part of Warm-up that lives in the system database; it is the seam of the tests of the HTTP layer, which have no
// system database. It must be called before the first use of Warmup.
func (o *Ops) UseWarmup(c *warmup.Core) {
	o.warmupOnce.Do(func() { o.warmupCore = c })
}
