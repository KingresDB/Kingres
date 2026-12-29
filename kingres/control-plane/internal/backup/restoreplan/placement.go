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
// When the two differ the rebuild of the standbys is refused and the restore stops with the clients held. Placement finds that out before anything is stopped.

// PrimaryMove is one recorded promotion that moved the primary of a group from one server to another.
type PrimaryMove struct {
	Group    int
	At       time.Time
	From, To string
}

// RegisteredNode is a row of the node catalogue of the sharding extension. A promotion swaps the roles of two rows and leaves their ids on their hosts.
type RegisteredNode struct {
	Group int
	Host  string
}

// MovedPrimary is a group whose primary ran at the restore point on another server than it does now.
type MovedPrimary struct {
	Group     int
	Then, Now string
}

// Placement says, for every primary of a restore point, whether it ran on another server than now. The first source is the node that the point recorded: while the
// catalogue still has it, its host is the server of the point. When it is gone (a standby that was made again under another id, a removed server) the recorded promotions
// are read back from where the primary runs now. moved lists the groups that differ; uncertain lists those of which neither source says for certain. A group with no
// server now is left to the check of the topology.
func Placement(point time.Time, primaries []PointNode, registered map[int]RegisteredNode, moves []PrimaryMove, now map[int]string) (moved []MovedPrimary, uncertain []int) {
	ms := slices.Clone(moves)
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].At.Before(ms[j].At) })
	for _, p := range primaries {
		g := p.GroupID
		cur := now[g]
		if cur == "" {
			continue
		}
		recorded, after, whole := readBack(point, g, ms, cur)
		then := ""
		if n, ok := registered[p.NodeID]; ok && n.Group == g {
			then = n.Host
			// an id of a removed node can be given out again: promotions that say otherwise leave the question open, unless both say that the primary ran elsewhere
			// than now (then it did move, and the host of the node is named)
			if after && whole && recorded != then && (then == cur || recorded == cur) {
				then = ""
			}
		} else {
			switch {
			case after && whole:
				then = recorded
			case after && recorded != cur:
				then = recorded // the first move after the point left another server than the one of now
			}
		}
		switch {
		case then == "":
			uncertain = append(uncertain, g)
		case then != cur:
			moved = append(moved, MovedPrimary{Group: g, Then: then, Now: cur})
		}
	}
	return moved, uncertain
}

// readBack reads the recorded promotions of a group (ordered by time) against its server now: then is the server that the first promotion after the point left (cur when
// there is none), after says that there is one, whole that every record starts where the one before it ended and the last one ends where the primary runs now.
func readBack(point time.Time, group int, moves []PrimaryMove, cur string) (then string, after, whole bool) {
	then, whole = cur, true
	at := ""
	for _, m := range moves {
		if m.Group != group {
			continue
		}
		if m.At.After(point) && !after {
			then, after = m.From, true
		}
		whole = whole && (at == "" || m.From == at)
		at = m.To
	}
	whole = whole && (at == "" || at == cur)
	return then, after, whole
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
		text += " Switch over first, then ask for the plan again: " + strings.Join(cmds, " and, after that has ended, ") +
			". The target needs a ready standby of the group (where it has none, raise the replica count first)."
	}
	if len(gone) > 0 {
		text += fmt.Sprintf(" No server %s is in the cluster now: add a server under that address again and switch over to it when its standby is ready, or choose a restore point taken after the move.", strings.Join(gone, ", "))
	} else {
		text += " Or choose a restore point taken after the move."
	}
	return text
}

// UncertainPlacementNote is the note of a plan for groups whose place at the restore point is not known for certain.
func UncertainPlacementNote(groups []int) string {
	var n []string
	for _, g := range groups {
		n = append(n, fmt.Sprint(g))
	}
	return "it is not known for certain on which server the primary of shard group " + strings.Join(n, ", ") +
		" ran at this restore point: its node is not in the catalogue any more, or the records of switchovers and failovers do not agree with it. A restore of a cluster to a point " +
		"at which a primary ran on another server than it does now stops at the rebuild of the standbys with the clients held: make sure of it before you start"
}
