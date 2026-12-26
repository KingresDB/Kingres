// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// kindPrimaryHeldBack is the alert about a primary that a server holds back because the cluster has not confirmed it (ADR 0091). The held server
// often cannot write to the system database, so the manager leader raises it from what every server answers in GET /lease/state. It ends when the
// server answers and no longer holds that primary back, or when the server is not a member any more; a server that does not answer keeps it.
// Nobody can store it while the held primary is the one of the map group (the system database): the log and /readyz say it there.
const kindPrimaryHeldBack = "primaryHeldBack"

const heldAlertEvery = 10 * time.Second

// heldAlerts asks every server what it holds back and returns, for each server that answered, the conditions of its scope (none ends them).
func heldAlerts(ctx context.Context, self string, members []string, own []lease.HeldPrimary,
	read func(ctx context.Context, server string) ([]lease.HeldPrimary, error)) map[string][]monitor.Condition {
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := map[string][]monitor.Condition{}
	add := func(server string, held []lease.HeldPrimary) {
		conds := []monitor.Condition{}
		for _, h := range held {
			conds = append(conds, monitor.Condition{Kind: kindPrimaryHeldBack, Severity: "critical", Subject: fmt.Sprintf("server:%s|group:%d", server, h.Group),
				Message: fmt.Sprintf("The primary of shard group %d on %s is held back and is not started: %s", h.Group, server, h.Reason)})
		}
		mu.Lock()
		defer mu.Unlock()
		out[server] = conds
	}
	for _, s := range members {
		if s == self {
			add(s, own)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if held, err := read(cctx, s); err == nil {
				add(s, held)
			}
		}()
	}
	wg.Wait()
	return out
}

func startHeldAlerts(d *haDeps, mgr *lease.Manager, read func(ctx context.Context, server string) ([]lease.HeldPrimary, error)) {
	if d.Leaders == nil {
		return
	}
	d.WG.Add(1)
	go func() {
		defer d.WG.Done()
		t := time.NewTicker(heldAlertEvery)
		defer t.Stop()
		for {
			select {
			case <-d.BG.Done():
				return
			case <-t.C:
			}
			ctx, cancel := context.WithTimeout(d.BG, 15*time.Second)
			reconcileHeldAlerts(ctx, d, mgr, read)
			cancel()
		}
	}()
}

func reconcileHeldAlerts(ctx context.Context, d *haDeps, mgr *lease.Manager, read func(ctx context.Context, server string) ([]lease.HeldPrimary, error)) {
	if id, err := d.Leaders.Get(ctx); err != nil || id != d.ServerHost {
		return
	}
	members := mgr.Members()
	if len(members) == 0 {
		return
	}
	scopes := heldAlerts(ctx, d.ServerHost, members, mgr.Held(), read)
	c, err := d.Svc.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	now := time.Now()
	for server, conds := range scopes {
		if err := monitor.ReconcileScope(ctx, c, "server:"+server, conds, map[string]bool{kindPrimaryHeldBack: true}, now); err != nil {
			d.Log.Warn("updating the alert of a held primary", "server", server, "error", err)
		}
	}
	// A server that was removed is not asked any more: its alert ends here.
	if _, err := c.Exec(ctx, `UPDATE kingres_cp.alert SET cleared_at = $2 WHERE kind = $1 AND cleared_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM unnest($3::text[]) s WHERE left(subject, length(s) + 8) = 'server:' || s || '|')`, kindPrimaryHeldBack, now, members); err != nil {
		d.Log.Warn("ending the alerts of held primaries of removed servers", "error", err)
	}
}
