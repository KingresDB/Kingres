// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The kill switch (design 9.2). It is cluster-wide and not per database: kingres_shard.atomic_visibility_kill on every instance, set by a reload, so that every
// statement that starts after the reload runs as in 0.1.0. Recording goes on (a row costs little and keeps the evidence continuous), so no gap is entered and
// switching back is safe. The switch is a request that answers at once and not a task: the wanted state is stored first, the nodes are told in parallel, and the keeper
// tells again the nodes that were away until they agree.

func killView(k KillState, pending []string) api.AtomicVisibilityKill {
	out := api.AtomicVisibilityKill{Active: k.Active, PendingServerIds: pending}
	if out.PendingServerIds == nil {
		out.PendingServerIds = []string{}
	}
	if !k.Since.IsZero() {
		t := k.Since.UTC()
		out.Since = &t
	}
	if k.By != "" {
		out.By = ptr(k.By)
	}
	return out
}

// SetKill is killAtomicVisibility (on) and unkillAtomicVisibility (off). It is idempotent. The answer lists the servers that have not applied the state yet.
func (s *Service) SetKill(ctx context.Context, actor string, on bool) (api.AtomicVisibilityKill, error) {
	cur, err := s.cfg.Store.Kill(ctx)
	if err != nil {
		return api.AtomicVisibilityKill{}, err
	}
	if cur.Active != on || cur.Since.IsZero() {
		cur = KillState{Active: on, Since: s.cfg.Clock.Wall().UTC(), By: actor}
		if err := s.cfg.Store.PutKill(ctx, cur); err != nil {
			return api.AtomicVisibilityKill{}, err
		}
	}
	nodes, err := s.nodes(ctx, false)
	if err != nil {
		return killView(cur, nil), err
	}
	errs := s.eachNode(ctx, nodes, func(cx context.Context, n Node) error { return s.cfg.Ext.SetKill(cx, n, on) })
	set := map[string]bool{}
	for i, e := range errs {
		if e != nil {
			set[nodes[i].Host] = true
			s.log.Warn("atomic visibility: the kill switch could not be applied on a node", "node", nodes[i].ID, "error", e)
		}
	}
	pending := make([]string, 0, len(set))
	for h := range set {
		pending = append(pending, h)
	}
	sort.Strings(pending)
	s.audit(ctx, actor, AuditKillApplied, "", "success", map[string]any{"kill": on, "pendingServers": pending})
	return killView(cur, pending), nil
}

// Kill reads the state of the switch for the status of a database; the nodes are not asked here.
func (s *Service) Kill(ctx context.Context) (KillState, error) { return s.cfg.Store.Kill(ctx) }
