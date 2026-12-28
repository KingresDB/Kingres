// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreplan

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// A restore of a cluster puts each primary back on the server where it runs now, while the restored system database names the server that held it at the restore point.
// When the two differ the rebuild of the standbys is refused and the restore stops with the clients held. Placement finds that out before anything is stopped, from the
// recorded switchovers and failovers read backwards from where the primaries run now.

// PrimaryMove is one recorded promotion that moved the primary of a group from one server to another.
type PrimaryMove struct {
	Group    int
	At       time.Time
	From, To string
}

// MovedPrimary is a group whose primary ran at the restore point on another server than it does now.
type MovedPrimary struct {
	Group     int
	Then, Now string
}

// Placement compares, for every group, where its primary ran at the time point with now. moved lists the groups that differ; uncertain lists those for which the records
// do not agree with each other or with the present, so that nothing is claimed about them. A group with no server now is left to the check of the topology.
func Placement(point time.Time, groups []int, moves []PrimaryMove, now map[int]string) (moved []MovedPrimary, uncertain []int) {
	ms := slices.Clone(moves)
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].At.Before(ms[j].At) })
	for _, g := range groups {
		cur := now[g]
		if cur == "" {
			continue
		}
		var before, after []PrimaryMove
		for _, m := range ms {
			switch {
			case m.Group != g:
			case m.At.After(point):
				after = append(after, m)
			default:
				before = append(before, m)
			}
		}
		then := cur
		if len(after) > 0 {
			then = after[0].From
		}
		// every record starts where the one before it ended, and the last ends where the primary runs now
		whole := true
		at := then
		if len(before) > 0 {
			whole = before[len(before)-1].To == then
		}
		for _, m := range after {
			whole = whole && m.From == at
			at = m.To
		}
		whole = whole && at == cur
		switch {
		case !whole:
			uncertain = append(uncertain, g)
		case then != cur:
			moved = append(moved, MovedPrimary{Group: g, Then: then, Now: cur})
		}
	}
	return moved, uncertain
}

// MovedRefusalText names every moved group with both servers and says what to do. members are the ids of the servers of the cluster now.
func MovedRefusalText(pointName string, moved []MovedPrimary, members []string) string {
	var named, gone []string
	byNow := map[string][]MovedPrimary{}
	var from []string
	for _, m := range moved {
		named = append(named, fmt.Sprintf("shard group %d ran on %s and runs on %s", m.Group, m.Then, m.Now))
		if !slices.Contains(members, m.Then) {
			if !slices.Contains(gone, m.Then) {
				gone = append(gone, m.Then)
			}
			continue
		}
		if _, ok := byNow[m.Now]; !ok {
			from = append(from, m.Now)
		}
		byNow[m.Now] = append(byNow[m.Now], m)
	}
	text := fmt.Sprintf("the primaries do not run where they ran at the restore point %q: %s. A restore keeps each primary on the server where it runs now, so this one would stop at the rebuild of the standbys with the clients held.",
		pointName, strings.Join(named, "; "))
	if len(from) > 0 {
		var cmds []string
		for _, s := range from {
			var groups, targets []string
			for _, m := range byNow[s] {
				groups = append(groups, fmt.Sprint(m.Group))
				targets = append(targets, fmt.Sprintf(`{"shardGroupId":%d,"serverId":%q}`, m.Group, m.Then))
			}
			cmds = append(cmds, fmt.Sprintf("kingres-cli server failover %s --mode graceful --groups %s --targets '[%s]'", s, strings.Join(groups, ","), strings.Join(targets, ",")))
		}
		text += " Switch over first, then ask for the plan again: " + strings.Join(cmds, " ; ")
	}
	if len(gone) > 0 {
		text += fmt.Sprintf(" No server %s is in the cluster now: add a server under that address again and switch over to it when its standby is ready, or choose a restore point taken after the move.", strings.Join(gone, ", "))
	} else {
		text += " Or choose a restore point taken after the move."
	}
	return text
}

// UncertainPlacementNote is the note of a plan for groups whose place at the restore point the records do not settle.
func UncertainPlacementNote(groups []int) string {
	var n []string
	for _, g := range groups {
		n = append(n, fmt.Sprint(g))
	}
	return "the records of switchovers and failovers do not settle on which server the primary of shard group " + strings.Join(n, ", ") +
		" ran at this restore point. A restore of a cluster to a point at which a primary ran on another server than it does now stops at the rebuild of the standbys with the clients held: make sure of it before you start"
}
