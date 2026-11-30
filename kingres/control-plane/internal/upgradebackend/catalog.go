// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"sort"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// SysCatalog is the CatalogPort over the tables of the system database (kingres_cp): the standbys that the leader records, what it last knew of each group's replication, the open
// alerts, the unfinished tasks and the durability of the databases. The leader's own records are what the preflight and the wait step read; a fact that these tables do not hold is
// not invented here.
type SysCatalog struct{ DB upgradesvc.DB }

var _ CatalogPort = SysCatalog{}

// Groups lists every group that has a standby or a recorded replication state. A group commits synchronously when a database of the cluster has the durability sync or syncApply
// (the setting is per database, a group serves them all, so one is enough to need its standby); its standby is in sync when the last check of the leader saw it stream
// synchronously; it has a synchronous standby when a standby of it is ready.
func (c SysCatalog) Groups(ctx context.Context) ([]upgradesvc.GroupFacts, error) {
	var sync bool
	if err := c.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.database_setting WHERE durability IN ('sync', 'syncApply'))`).Scan(&sync); err != nil {
		return nil, err
	}
	// The groups are the ones of the sharding catalog (the primaries that are active), and the ones that the records of the leader know. A group that has no standby has no record
	// of the leader at all, and is the one whose restart is an outage: the records alone would not list it.
	var hasNode bool
	if err := c.DB.QueryRow(ctx, `SELECT to_regclass('kingres.node') IS NOT NULL`).Scan(&hasNode); err != nil {
		return nil, err
	}
	source := `SELECT group_id FROM kingres_cp.standby UNION SELECT group_id FROM kingres_cp.group_replication_state`
	if hasNode {
		source += ` UNION SELECT group_id FROM kingres.node WHERE is_active AND role = 'primary'`
	}
	rows, err := c.DB.Query(ctx, `SELECT g.group_id,
			EXISTS (SELECT 1 FROM kingres_cp.standby s WHERE s.group_id = g.group_id AND s.state = 'ready' AND NOT s.needs_rebuild),
			COALESCE((SELECT r.sync_streaming FROM kingres_cp.group_replication_state r WHERE r.group_id = g.group_id), false)
		FROM (`+source+`) g ORDER BY g.group_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []upgradesvc.GroupFacts
	for rows.Next() {
		var id int64
		var ready, streaming bool
		if err := rows.Scan(&id, &ready, &streaming); err != nil {
			return nil, err
		}
		out = append(out, upgradesvc.GroupFacts{ID: id, SynchronousCommit: sync, HasSynchronousStandby: ready && sync, StandbyInSync: streaming})
	}
	return out, rows.Err()
}

// FailoverRunning: a failover or a restore of the preferred primaries is unfinished.
func (c SysCatalog) FailoverRunning(ctx context.Context) (bool, error) {
	var n int
	err := c.DB.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.task WHERE kind IN ('server.failover', 'replication.restorePreferredPrimaries') AND state IN ('pending', 'running', 'paused')`).Scan(&n)
	return n > 0, err
}

// LeaseLost: an alert of a lost lease is open.
func (c SysCatalog) LeaseLost(ctx context.Context) (bool, error) {
	var n int
	err := c.DB.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.alert WHERE kind = 'leaseLost' AND cleared_at IS NULL`).Scan(&n)
	return n > 0, err
}

// CriticalAlerts counts the open alerts of severity critical.
func (c SysCatalog) CriticalAlerts(ctx context.Context) (int, error) {
	var n int
	err := c.DB.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.alert WHERE severity = 'critical' AND cleared_at IS NULL`).Scan(&n)
	return n, err
}

// ActiveTaskKinds lists the kinds of the unfinished tasks.
func (c SysCatalog) ActiveTaskKinds(ctx context.Context) ([]string, error) {
	rows, err := c.DB.Query(ctx, `SELECT DISTINCT kind FROM kingres_cp.task WHERE state IN ('pending', 'running', 'paused') ORDER BY kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// ServerReplication says, for the wait step, whether the standbys that involve a server are all ready and not marked for a rebuild, whether every group whose primary the server ran
// at the last check had a synchronous standby streaming (when the cluster commits synchronously), and whether an alert of a lost lease names the server. detail names what is
// missing.
func (c SysCatalog) ServerReplication(ctx context.Context, server string) (standbysInSync, leasesHeld bool, detail string, err error) {
	var bad []int64
	rows, err := c.DB.Query(ctx, `SELECT group_id FROM kingres_cp.standby WHERE (server_id = $1 OR primary_server = $1) AND (state <> 'ready' OR needs_rebuild) ORDER BY group_id`, server)
	if err != nil {
		return false, false, "", err
	}
	for rows.Next() {
		var g int64
		if err := rows.Scan(&g); err != nil {
			rows.Close()
			return false, false, "", err
		}
		bad = append(bad, g)
	}
	rows.Close()
	var sync bool
	if err := c.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.database_setting WHERE durability IN ('sync', 'syncApply'))`).Scan(&sync); err != nil {
		return false, false, "", err
	}
	var notStreaming []int64
	if sync {
		rows, err := c.DB.Query(ctx, `SELECT group_id FROM kingres_cp.group_replication_state WHERE primary_server = $1 AND NOT COALESCE(sync_streaming, false) ORDER BY group_id`, server)
		if err != nil {
			return false, false, "", err
		}
		for rows.Next() {
			var g int64
			if err := rows.Scan(&g); err != nil {
				rows.Close()
				return false, false, "", err
			}
			notStreaming = append(notStreaming, g)
		}
		rows.Close()
	}
	var lost int
	if err := c.DB.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.alert WHERE kind = 'leaseLost' AND cleared_at IS NULL AND position($1 in subject) > 0`, server).Scan(&lost); err != nil {
		return false, false, "", err
	}
	standbysInSync, leasesHeld = len(bad) == 0 && len(notStreaming) == 0, lost == 0
	switch {
	case len(bad) > 0:
		detail = "the standbys of group(s) " + groupList(bad) + " are not ready"
	case len(notStreaming) > 0:
		detail = "group(s) " + groupList(notStreaming) + " have no synchronous standby streaming"
	case lost > 0:
		detail = "a lease of the server is lost"
	}
	return standbysInSync, leasesHeld, detail, nil
}

func groupList(ids []int64) string {
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	s := ""
	for i, g := range ids {
		if i > 0 {
			s += ", "
		}
		s += strconv.FormatInt(g, 10)
	}
	return s
}
