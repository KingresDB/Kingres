// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package restartcard builds the card "Archiving needs a restart of N instances" (design 9.3, R2, B-h). Switching backup on stages the archive parameters and never
// restarts anything, because archive_mode is read at a restart; the card tells the administrator which instances wait, what each restart costs, in which order they are
// restarted and every other staged change that the same restart takes. It starts nothing: the restart is the task config.restart (restartPendingInstances with
// acknowledgeDowntime), which an administrator starts, and the card has no timer.
package restartcard

import (
	"sort"
)

// Item is one running instance of one server and what waits for its restart.
type Item struct {
	ServerID string `json:"serverId"`
	Instance int    `json:"instance"`
	Group    int32  `json:"group"`
	// Role is "primary" or "standby".
	Role string `json:"role"`
	// ArchivePending is true while archive_mode waits; Pending lists every setting that waits, archive_mode included.
	ArchivePending bool     `json:"archivePending"`
	Pending        []string `json:"pending"`
	// BehindSegments is how many WAL segments of the instance wait to be archived and LastSuccessUnix when the archiver last archived one (0: never): the two numbers of
	// the metrics kingres_backup_archive_behind_segments and kingres_backup_archive_last_success_timestamp_seconds, read by the monitor of the server that runs the instance.
	BehindSegments  int   `json:"behindSegments,omitempty"`
	LastSuccessUnix int64 `json:"lastSuccessUnix,omitempty"`
}

// Step is one instance in the order of the restart.
type Step struct {
	ServerID string `json:"serverId"`
	Instance int    `json:"instanceId"`
	Group    int32  `json:"group"`
	Role     string `json:"role"`
	// ArchiveWaiting is true when archive_mode is one of what waits in this instance.
	ArchiveWaiting bool `json:"archiveWaiting"`
	// Downtime is true when the restart of this instance is downtime for its shard group: a primary restarts, writes to its buckets fail until it is back (K26).
	Downtime bool `json:"downtime"`
}

// Staged is one staged change that the restart takes, besides or with the archive's.
type Staged struct {
	ServerID string `json:"serverId"`
	Instance int    `json:"instanceId"`
	Name     string `json:"name"`
}

// Card is what the Backup page shows.
type Card struct {
	// Needed is false when no instance waits for the archive restart.
	Needed bool `json:"needed"`
	// Servers are the servers to restart, in the order of the restart (config.restart takes them one at a time and stops at the first failure).
	Servers []string `json:"serverIds"`
	// Steps are the instances that the restart of those servers restarts, standbys before primaries and the map group last.
	Steps []Step `json:"steps"`
	// DowntimeGroups are the shard groups whose primary restarts.
	DowntimeGroups []int32 `json:"downtimeGroups"`
	// Staged lists every staged change in the instances of Steps: a restart takes all of them, not only the archive's, and the typed confirmation of the restart shows them.
	Staged []Staged `json:"staged"`
}

// MapGroup is the shard group that holds the system database.
const MapGroup int32 = 0

func rank(s Step) int {
	switch {
	case s.Role != "primary":
		return 0
	case s.Group != MapGroup:
		return 1
	}
	return 2 // the primary of the map group restarts last: the task engine runs on it
}

// Build makes the card from the readings of the instances of every server. The servers to restart are those that have at least one instance with archive_mode
// waiting; config.restart restarts every instance of such a server that waits for anything, and the card lists exactly those instances and every change they take.
func Build(items []Item) Card {
	servers := map[string]bool{}
	for _, it := range items {
		if it.ArchivePending {
			servers[it.ServerID] = true
		}
	}
	c := Card{Steps: []Step{}, Servers: []string{}, DowntimeGroups: []int32{}, Staged: []Staged{}}
	if len(servers) == 0 {
		return c
	}
	c.Needed = true
	down := map[int32]bool{}
	for _, it := range items {
		if !servers[it.ServerID] || len(it.Pending) == 0 {
			continue
		}
		st := Step{ServerID: it.ServerID, Instance: it.Instance, Group: it.Group, Role: it.Role, ArchiveWaiting: it.ArchivePending, Downtime: it.Role == "primary"}
		c.Steps = append(c.Steps, st)
		if st.Downtime {
			down[it.Group] = true
		}
		for _, n := range it.Pending {
			c.Staged = append(c.Staged, Staged{ServerID: it.ServerID, Instance: it.Instance, Name: n})
		}
	}
	sort.SliceStable(c.Steps, func(i, j int) bool {
		a, b := c.Steps[i], c.Steps[j]
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra < rb
		}
		if a.ServerID != b.ServerID {
			return a.ServerID < b.ServerID
		}
		return a.Instance < b.Instance
	})
	seen := map[string]bool{}
	for _, s := range c.Steps {
		if !seen[s.ServerID] {
			seen[s.ServerID] = true
			c.Servers = append(c.Servers, s.ServerID)
		}
	}
	for g := range down {
		c.DowntimeGroups = append(c.DowntimeGroups, g)
	}
	sort.Slice(c.DowntimeGroups, func(i, j int) bool { return c.DowntimeGroups[i] < c.DowntimeGroups[j] })
	sort.SliceStable(c.Staged, func(i, j int) bool {
		a, b := c.Staged[i], c.Staged[j]
		if a.ServerID != b.ServerID {
			return a.ServerID < b.ServerID
		}
		if a.Instance != b.Instance {
			return a.Instance < b.Instance
		}
		return a.Name < b.Name
	})
	return c
}

// OtherChanges returns the staged changes of the card that are not archive_mode: what the typed confirmation of the restart must show besides the archive.
func (c Card) OtherChanges() []Staged {
	var o []Staged
	for _, s := range c.Staged {
		if s.Name != "archive_mode" {
			o = append(o, s)
		}
	}
	return o
}
