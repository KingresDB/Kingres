// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
)

// anyProbeFails reports whether one of the probes fails: the instance counts as reachable only when it answers on every route that kingresd reads the
// catalog by. The service connection of this server goes over the unix socket, the store (the leader, the sign-in) over the TCP address of the system
// DSN; an instance that had lost its TCP address to a port that was in use (PostgreSQL only warns) passed the first and failed the second, so that the
// server answered "not the leader" (403, which the leader's tasks do not repeat) when it did not know the leader, instead of "not yet" (503).
func anyProbeFails(ctx context.Context, probes ...func(context.Context) error) bool {
	for _, p := range probes {
		if p(ctx) != nil {
			return true
		}
	}
	return false
}

// catalogRouteProbe connects to the system database by the DSN the store uses (and disconnects at once).
func catalogRouteProbe(dsn func() string) func(context.Context) error {
	return func(ctx context.Context) error {
		cfg, err := pgx.ParseConfig(dsn())
		if err != nil {
			return err
		}
		cluster.SafeSession(cfg)
		c, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			return err
		}
		return c.Close(context.WithoutCancel(ctx))
	}
}
