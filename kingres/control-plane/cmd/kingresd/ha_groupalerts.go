// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// groupAlertEvery is how often the manager leader looks at the primaries of the groups.
const groupAlertEvery = 5 * time.Second

// startGroupAlerts raises the alert unavailableBuckets, on the manager leader, for every shard group whose primary does not accept connections, and clears it
// when the primary answers again. Until now the overview said "critical" for such a group and no alert existed: the design lists the kind next to serverDown
// (ha-phase5-part2.md, 4) but no code raised it, and the server that runs the dead instance cannot store its own alert (the system database may be that
// instance). It looks at the same probe of the primaries as the overview (two failed connections in a row), so one lost packet raises nothing.
func startGroupAlerts(d *haDeps) error {
	if d.UnavailablePrimaries == nil || d.Leaders == nil || !d.Svc.Enabled() {
		return nil
	}
	d.WG.Add(1)
	go func() {
		defer d.WG.Done()
		t := time.NewTicker(groupAlertEvery)
		defer t.Stop()
		for {
			select {
			case <-d.BG.Done():
				return
			case <-t.C:
			}
			ctx, cancel := context.WithTimeout(d.BG, 20*time.Second)
			reconcileGroupAlerts(ctx, d)
			cancel()
		}
	}()
	return nil
}

func reconcileGroupAlerts(ctx context.Context, d *haDeps) {
	if id, err := d.Leaders.Get(ctx); err != nil || id != d.ServerHost {
		return
	}
	groups, err := d.UnavailablePrimaries(ctx)
	if err != nil {
		return // the catalog cannot be read now: nothing is raised or cleared on a guess
	}
	var conds []monitor.Condition
	for _, g := range groups {
		conds = append(conds, monitor.Condition{Kind: "unavailableBuckets", Severity: "critical", Subject: fmt.Sprintf("cluster|group:%d", g),
			Message: fmt.Sprintf("The primary of shard group %d does not accept connections: the buckets of the group are unavailable.", g)})
	}
	c, err := d.Svc.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if err := monitor.ReconcileScope(ctx, c, "cluster", conds, map[string]bool{"unavailableBuckets": true}, time.Now()); err != nil {
		d.Log.Warn("updating the alerts of the groups without a primary", "error", err)
	}
}
