// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// ledgerExtraBound limits what the two reads of the publication and the anchoring may take: the status of the ledger is a page that is read often.
const ledgerExtraBound = 3 * time.Second

// fillLedgerExtras sets the publication and the anchoring of each status (contract 0.11.0 defined the members; before 0.4.1 no server filled them, so the console said
// that the server does not report them). A member stays nil when its service is not there or cannot be read, which is the honest "not reported", never a made-up "ok".
func (s *Server) fillLedgerExtras(ctx context.Context, items []api.LedgerStatus) {
	if len(items) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, ledgerExtraBound)
	defer cancel()
	var pub *api.LedgerPublication
	if s.deps.LedgerPublication != nil {
		if p, err := s.deps.LedgerPublication.Publication(ctx); err == nil {
			pub = &p
		}
	}
	var tg *api.LedgerAnchorTargetList
	if s.deps.LedgerAnchoring != nil {
		if l, err := s.deps.LedgerAnchoring.Targets(ctx); err == nil {
			tg = &l
		}
	}
	for i := range items {
		if pub != nil {
			items[i].Publication = publicationOf(*pub, items[i].DatabaseName)
		}
		if tg != nil {
			items[i].Anchoring = anchoringOf(*tg)
		}
	}
}

// publicationOf summarises the logs of one database: off when publication is off, diverged when any log of it diverged, otherwise ok. "behind" is not claimed: the
// collector does not know the interval a log is due at.
func publicationOf(p api.LedgerPublication, db string) *api.LedgerStatusPublication {
	out := &api.LedgerStatusPublication{Enabled: p.Enabled, State: "off"}
	if !p.Enabled {
		return out
	}
	out.State = "ok"
	for _, l := range p.Logs {
		if l.Database != db {
			continue
		}
		if l.State == "diverged" {
			out.State = "diverged"
		}
		if l.LastCheckpointAt != nil && (out.LastCheckpointAt == nil || l.LastCheckpointAt.After(*out.LastCheckpointAt)) {
			t := *l.LastCheckpointAt
			out.LastCheckpointAt = &t
		}
	}
	return out
}

// anchoringOf summarises the enabled targets: none without any, failed when one failed, behind when one is behind, otherwise ok.
func anchoringOf(l api.LedgerAnchorTargetList) *api.LedgerStatusAnchoring {
	out := &api.LedgerStatusAnchoring{State: "none"}
	rank := map[string]int{"ok": 1, "behind": 2, "failed": 3}
	worst := 0
	for _, t := range l.Items {
		if !t.Enabled {
			continue
		}
		out.Targets++
		if t.NewestAnchoredAt != nil && (out.NewestAnchoredAt == nil || t.NewestAnchoredAt.After(*out.NewestAnchoredAt)) {
			x := *t.NewestAnchoredAt
			out.NewestAnchoredAt = &x
		}
		r := rank[t.State]
		if r == 0 {
			r = 1
		}
		if r > worst {
			worst = r
		}
	}
	for k, v := range rank {
		if v == worst {
			out.State = k
		}
	}
	return out
}
