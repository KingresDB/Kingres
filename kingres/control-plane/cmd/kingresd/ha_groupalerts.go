// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/supervise"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

const (
	// groupAlertEvery is how often the manager leader looks at the primaries of the groups.
	groupAlertEvery = 5 * time.Second
	// groupAlertHold is how many looks the alert of a group stays open after the primary answers again: a primary that starts and dies again (a crash loop)
	// answers between its crashes, and a planned restart ends the alert only after a short while. The leader sees a loop on another server only as a primary
	// that answers now and then, so the hold is two looks longer than the longest pause of a loop (supervise.DefaultMaxPause): the alert of a loop on any
	// server stays open until the loop ends, and closes about a minute after the last crash.
	groupAlertHold = int(supervise.DefaultMaxPause/groupAlertEvery) + 2
	// groupAlertWarnEvery bounds the log line about an alert that cannot be stored.
	groupAlertWarnEvery = 5 * time.Minute
)

// groupAlertState is what the leader remembers between two looks.
type groupAlertState struct {
	// left counts, per group, the looks that remain in which its alert is kept although the primary answers.
	left     map[int32]int
	lastWarn time.Time
}

// conditions makes the conditions of one look: the groups whose primary does not answer, the groups whose primary on this server crashes again and again
// (looping) and the groups that were down within the last groupAlertHold looks.
func (st *groupAlertState) conditions(down, looping []int32) []monitor.Condition {
	if st.left == nil {
		st.left = map[int32]int{}
	}
	msg := map[int32]string{}
	for _, g := range down {
		msg[g] = fmt.Sprintf("The primary of shard group %d does not accept connections: the buckets of the group are unavailable.", g)
		st.left[g] = groupAlertHold
	}
	for _, g := range looping {
		if _, ok := msg[g]; !ok {
			msg[g] = fmt.Sprintf("The primary of shard group %d crashes again soon after it is started again: the buckets of the group are unavailable between the crashes.", g)
		}
		st.left[g] = groupAlertHold
	}
	for g, n := range st.left {
		if _, ok := msg[g]; ok {
			continue
		}
		if n <= 0 {
			delete(st.left, g)
			continue
		}
		st.left[g] = n - 1
		msg[g] = fmt.Sprintf("The primary of shard group %d answers again; the alert closes after a short while.", g)
	}
	groups := make([]int32, 0, len(msg))
	for g := range msg {
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i] < groups[j] })
	var conds []monitor.Condition
	for _, g := range groups {
		conds = append(conds, monitor.Condition{Kind: "unavailableBuckets", Severity: "critical", Subject: fmt.Sprintf("cluster|group:%d", g), Message: msg[g]})
	}
	return conds
}

// warnDue says whether the log line about an alert that cannot be stored is due now, and counts it as told.
func (st *groupAlertState) warnDue(now time.Time) bool {
	if st.lastWarn.IsZero() || now.Sub(st.lastWarn) >= groupAlertWarnEvery {
		st.lastWarn = now
		return true
	}
	return false
}

// startGroupAlerts raises the alert unavailableBuckets, on the manager leader, for every shard group whose primary does not accept connections, and clears it
// when the primary answers again. Until now the overview said "critical" for such a group and no alert existed: the design lists the kind next to serverDown
// (ha-phase5-part2.md, 4) but no code raises it, and the server that runs the dead instance cannot store its own alert (the system database may be that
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
		st := &groupAlertState{}
		for {
			select {
			case <-d.BG.Done():
				return
			case <-t.C:
			}
			ctx, cancel := context.WithTimeout(d.BG, 20*time.Second)
			reconcileGroupAlerts(ctx, d, st)
			cancel()
		}
	}()
	return nil
}

func reconcileGroupAlerts(ctx context.Context, d *haDeps, st *groupAlertState) {
	if id, err := d.Leaders.Get(ctx); err != nil || id != d.ServerHost {
		st.left = nil // only the leader keeps the alerts open; a new leader begins with what it sees
		return
	}
	down, err := d.UnavailablePrimaries(ctx)
	if err != nil {
		return // the catalog cannot be read now: nothing is raised or cleared on a guess
	}
	var looping []int32
	if d.Supervisor != nil {
		for _, p := range d.Supervisor.Looping() {
			if p.Group >= 0 {
				looping = append(looping, p.Group)
			}
		}
	}
	conds := st.conditions(down, looping)
	c, err := d.Svc.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		// The system database lives in the primary of the map group: when that primary is the one that is down, the alert about it cannot be stored by
		// anybody (the overview still says critical). Say so, now and then, so that the missing alert is not a silent one.
		if len(conds) > 0 && st.warnDue(time.Now()) {
			d.Log.Warn("the alert about shard groups without a primary cannot be stored: the system database is not reachable (the primary of the group that holds it may be the one that is down)", "groups", len(conds), "error", err)
		}
		return
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if err := monitor.ReconcileScope(ctx, c, "cluster", conds, map[string]bool{"unavailableBuckets": true}, time.Now()); err != nil {
		d.Log.Warn("updating the alerts of the groups without a primary", "error", err)
	}
}
