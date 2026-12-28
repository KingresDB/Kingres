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

const (
	// proofTTL is how long one answer of the members is used; the catalog's leader is cached as long (leader.Resolver).
	proofTTL = 2 * time.Second
	// proofTimeout bounds one question to the members. It is below the 2 seconds that a held-back server waits for GET /leader.
	proofTimeout = 1500 * time.Millisecond
)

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
// server's own grantor already names another running holder than the catalog does. A leader of the catalog that was once overridden by
// a proof is not followed again when the proof lapses: until the catalog names another server, or the own grantor names that one as the
// holder again, the answer is then nobody.
type leaderProof struct {
	leases leaseProofs
	self   string
	log    *slog.Logger
	now    func() time.Time

	mu         sync.Mutex
	asked      string // the recorded holder that the answer below was asked for
	proven     string
	at         time.Time
	overridden string        // the leader of the catalog that a proof overrode, "" none
	flight     chan struct{} // closed when the question under way ends; nil: none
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
	proven := ""
	if held != "" && held != catalog && held != p.self {
		proven = p.ask(ctx, held, catalog)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if proven != "" {
		if catalog != "" && proven != catalog {
			p.overridden = catalog
		}
		return proven
	}
	if p.overridden != "" && (catalog != "" && catalog != p.overridden || held == p.overridden) {
		p.overridden = ""
	}
	if p.overridden != "" {
		return ""
	}
	return catalog
}

// ask is what the members prove about held: the last answer while it is valid, else the answer of one question, which every caller
// that comes while it runs waits for. No lock is held while the members are asked.
func (p *leaderProof) ask(ctx context.Context, held, catalog string) string {
	for {
		p.mu.Lock()
		if p.asked == held && p.now().Sub(p.at) < proofTTL {
			defer p.mu.Unlock()
			return p.proven
		}
		if f := p.flight; f != nil {
			p.mu.Unlock()
			select {
			case <-f:
				continue
			case <-ctx.Done():
				return ""
			}
		}
		done := make(chan struct{})
		p.flight = done
		was := p.proven
		p.mu.Unlock()

		// The question is for every waiting caller: it does not end with the context of the one that started it.
		qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), proofTimeout)
		proven := p.leases.ProveHolder(qctx, mapgroup.Group)
		cancel()

		p.mu.Lock()
		p.asked, p.proven, p.at, p.flight = held, proven, p.now(), nil
		p.mu.Unlock()
		close(done)
		if proven != "" && proven != was {
			p.log.Warn("the copy of the catalog on this server names another manager leader than the leases of the map group prove; the proven one is followed",
				"catalog_leader", catalog, "proven_leader", proven)
		}
		return proven
	}
}
