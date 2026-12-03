// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/membership"
)

// peerCaller is what notifyPeers needs of the membership manager.
type peerCaller interface {
	Do(ctx context.Context, serverID, method, path string, in, out any) error
}

// notifyPeers tells every other trusted server that this one is up, so that it
// looks the address of this server up at once (K21-C3). The call is additive: a
// peer of an older version answers 404 and is left to its own interval, and a
// peer that is down is not waited for.
func notifyPeers(ctx context.Context, svc *cluster.Service, members *membership.Manager, self string, log *slog.Logger) {
	notifyEach(ctx, svc.TrustedPeers(), self, members.Client, log)
}

func notifyEach(ctx context.Context, peers []string, self string, c peerCaller, log *slog.Logger) {
	for _, p := range peers {
		if p == self || ctx.Err() != nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if err := c.Do(cctx, p, "POST", "/peers/refresh", nil, nil); err != nil && log != nil {
			log.Debug("a peer could not be told to refresh", "server", p, "error", err)
		}
		cancel()
	}
}
