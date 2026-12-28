// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover/mapgroup"
)

// proofTTL is how long one answer of the members is used; the catalog's leader is cached as long (leader.Resolver).
const proofTTL = 2 * time.Second

// leaseProofs is what leaderProof needs of the lease manager (*lease.Manager).
type leaseProofs interface {
	RecordedHolder(group int32) string
	ProveHolder(ctx context.Context, group int32) string
}

// leaderProof corrects the manager leader that this server's copy of the catalog names when the leases prove another one. The copy of a
// server that keeps a standby of the map group as its own follows the primary it was last pointed at; after the map group moved between
// two other servers it names the old leader, and it can be pointed at the new one only by a call that it refuses from that leader.
//
// The proof is lease.Manager.ProveHolder: a majority of the members, never the word of the caller. It is asked for only when this
// server's own grantor already names another running holder than the catalog does.
type leaderProof struct {
	leases leaseProofs
	self   string
	log    *slog.Logger
	now    func() time.Time

	mu     sync.Mutex
	asked  string // the recorded holder that the answer below was asked for
	proven string
	at     time.Time
}

func newLeaderProof(leases leaseProofs, self string, log *slog.Logger) *leaderProof {
	return &leaderProof{leases: leases, self: self, log: log, now: time.Now}
}

// over is the leader to authorize with when the catalog of this server names catalog ("" when it names none or cannot be read).
func (p *leaderProof) over(ctx context.Context, catalog string) string {
	if p == nil {
		return catalog
	}
	held := p.leases.RecordedHolder(mapgroup.Group)
	if held == "" || held == catalog || held == p.self {
		return catalog
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.asked != held || p.now().Sub(p.at) >= proofTTL {
		was := p.proven
		p.asked, p.proven = held, p.leases.ProveHolder(ctx, mapgroup.Group)
		p.at = p.now()
		if p.proven != "" && p.proven != was {
			p.log.Warn("the copy of the catalog on this server names another manager leader than the leases of the map group prove; the proven one is followed",
				"catalog_leader", catalog, "proven_leader", p.proven)
		}
	}
	if p.proven == "" {
		return catalog
	}
	return p.proven
}
