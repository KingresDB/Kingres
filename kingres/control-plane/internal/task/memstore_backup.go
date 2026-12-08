// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import "encoding/json"

// The exclusion of the backup feature (migration 0054, KX013 to KX016), mirrored for the in-memory store. The sets are the ones of the migration; BackupExclusionRules
// exposes the matrix so that a test of the database trigger and a test of this mirror read the same table.

// backupGiveWay are the kinds of the first row of the matrix: a task of these kinds gives way (KX013).
var backupGiveWay = map[string]bool{"backup.enable": true, "backup.disable": true, "backup.run": true, "backup.restorepoint": true, "backup.expire": true,
	"backup.verify": true, "backup.restore.table": true, "backup.restore.database": true}

// backupRefusers are the kinds that a task of backupGiveWay is refused beside (KX013).
var backupRefusers = map[string]bool{"server.add": true, "server.remove": true, "server.leave": true, "server.failover": true, "replication.restorePreferredPrimaries": true,
	"config.restart": true, "config.apply": true, "preload.update": true, "preload.check": true, "rebalance": true, "bucket.split": true, "schema.move": true,
	"wal.move": true, "cluster.upgrade": true, "cluster.upgrade.image": true, "backup.restore.cluster": true, "backup.restore.instance": true, "backup.restore.rollback": true}

// backupRestores are the kinds of a restore that is alone (KX015). The exit of a failed upgrade is the package run only (cluster.upgrade is let through below); the image run is refused, as in the migration.
var backupRestores = map[string]bool{"backup.restore.cluster": true, "backup.restore.instance": true, "backup.restore.rollback": true, "backup.restore.cleanup": true}

// operationsFenced are the kinds that a cluster restore, an instance restore and a rollback refuse (KX014): an upgrade (either run) never starts beside one.
var operationsFenced = map[string]bool{"cluster.upgrade": true, "cluster.upgrade.image": true, "server.add": true, "server.remove": true, "server.leave": true, "config.restart": true, "config.apply": true,
	"preload.update": true, "preload.check": true, "rebalance": true, "bucket.split": true, "schema.move": true, "wal.move": true}

// failoversFenced are the kinds that a restore refuses (KX016), the failover class.
var failoversFenced = map[string]bool{"server.failover": true, "replication.restorePreferredPrimaries": true}

// BackupExclusion is the rule of migration 0054 for a task about to become active, against the tasks in others (all of them, in any state). It returns the SQLSTATE
// and the kind of the other task, or "" when the task is not refused.
func BackupExclusion(kind string, input json.RawMessage, others []Task) (code, other string) {
	for _, o := range others {
		switch {
		case backupGiveWay[kind] && backupRefusers[o.Kind] && o.State.Active():
			return "KX013", o.Kind
		case backupRestores[kind] && (o.State.Active()) && (backupRefusers[o.Kind] && o.Kind != "cluster.upgrade" || backupGiveWay[o.Kind] || backupRestores[o.Kind]):
			return "KX015", o.Kind
		case operationsFenced[kind] && (o.Kind == "backup.restore.cluster" || o.Kind == "backup.restore.instance" || o.Kind == "backup.restore.rollback") && o.State.Active():
			return "KX014", o.Kind
		case kind == "wal.move" && (o.Kind == "backup.run" || o.Kind == "backup.verify" || o.Kind == "backup.restore.table" || o.Kind == "backup.restore.database") &&
			(o.State == Pending || o.State == Running):
			return "KX014", o.Kind
		case failoversFenced[kind] && (o.State == Pending || o.State == Running) && (o.Kind == "backup.restore.cluster" || o.Kind == "backup.restore.rollback" ||
			o.Kind == "backup.restore.instance" && failoverTouchesRestore(input, o.Input)):
			return "KX016", o.Kind
		}
	}
	return "", ""
}

// failoverTouchesRestore reads the group of an instance restore (groupId) against the groups of a failover; a missing or empty list, or no group named, is every group.
func failoverTouchesRestore(failover, restore json.RawMessage) bool {
	var f struct {
		Groups []int64 `json:"groups"`
	}
	var r struct {
		GroupID *int64 `json:"groupId"`
	}
	_ = json.Unmarshal(failover, &f)
	_ = json.Unmarshal(restore, &r)
	if len(f.Groups) == 0 || r.GroupID == nil {
		return true
	}
	for _, g := range f.Groups {
		if g == *r.GroupID {
			return true
		}
	}
	return false
}

func (m *MemStore) backupExcludedLocked(t Task) error {
	others := make([]Task, 0, len(m.tasks))
	for _, o := range m.tasks {
		others = append(others, *o)
	}
	if code, other := BackupExclusion(t.Kind, t.Input, others); code != "" {
		return &ExcludedError{Kind: t.Kind, Other: other}
	}
	// KX013 by the state of the cluster (migration 0054): a backup or a restore point is not taken while an upgrade has left the cluster mixed. The detail is the target.
	if m.upgradeState == "mixed" && (t.Kind == "backup.run" || t.Kind == "backup.restorepoint") {
		return &ExcludedError{Kind: t.Kind, Other: m.upgradeTarget}
	}
	return nil
}
