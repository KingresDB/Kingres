// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import "strings"

// KindDatabaseAdopt is the task that adopts an existing database (issue 59, ADR 0070).
const KindDatabaseAdopt = "database.adopt"

// The exclusion of the adoption (migration 0990, a placeholder number; the codes KX-I59-A and KX-I59-B are placeholders that the integrator numbers at the merge):
//
//	KX-I59-A, both ways: database.adopt of a database against every task of D(db) of the same database.
//	KX-I59-B (the adoption gives way): database.adopt is refused while a failover, the restore of the preferred primaries, a change of the servers, a
//	rebalance, a move of the WAL, the restore of a cluster or of an instance or an upgrade is unfinished, or the cluster is mixed.
//	KX-I59-C (review of the branch, 2026-12-06): a failover and the restore of the preferred primaries are refused while a database.adopt is pending or running
//	(not paused); the adoption bounds its waits, so the exclusion is short. The other kinds above are not refused for an adoption, and database.adopt is not in
//	databaseOps: it creates and drops no database.

// adoptGivesWay are the kinds that a database.adopt is refused beside, in any unfinished state (a rebalance only pending or running, as in the database).
var adoptGivesWay = map[string]bool{"server.failover": true, "replication.restorePreferredPrimaries": true, "server.add": true, "server.remove": true, "server.leave": true,
	"cluster.upgrade": true, "wal.move": true, "backup.restore.cluster": true, "backup.restore.instance": true}

// AdoptDatabaseOf is the database that a task of kind works in, for the kinds that the adoption of that database excludes and is excluded by (D(db): the kinds
// of a database, a table, a schema, an extension, the ledger, the partition policy, the restore of a database or a table and the transfers); "" for every other
// task. It is the Go form of kingres_cp.task_adopt_database of migration 0990.
func AdoptDatabaseOf(kind, subjectType, subjectID string) string {
	in := false
	for _, p := range []string{"database.", "table.", "schema.", "extension.", "ledger.", "transfer."} {
		in = in || strings.HasPrefix(kind, p)
	}
	in = in || kind == "partition.maintain" || kind == "backup.restore.table" || kind == "backup.restore.database"
	if !in {
		return ""
	}
	switch subjectType {
	case "database", "ledgerVerification":
		return subjectID
	case "table", "extension", "schema":
		db, _, _ := strings.Cut(subjectID, "/")
		return db
	}
	return ""
}

// adoptExcludedLocked is the rule of the trigger of migration 0990 for a task that is about to be created.
func (m *MemStore) adoptExcludedLocked(t Task) error {
	if t.Kind == KindDatabaseAdopt {
		for _, o := range m.tasks {
			if o.State.Active() && AdoptDatabaseOf(o.Kind, o.SubjectType, o.SubjectID) == t.SubjectID {
				return &ExcludedError{Kind: t.Kind, Other: o.Kind}
			}
		}
		for _, o := range m.tasks {
			if (adoptGivesWay[o.Kind] && o.State.Active()) || (o.Kind == "rebalance" && (o.State == Pending || o.State == Running)) {
				return &ExcludedError{Kind: t.Kind, Other: o.Kind}
			}
		}
		if m.upgradeState == "mixed" {
			return &ExcludedError{Kind: t.Kind, Other: m.upgradeTarget}
		}
		return nil
	}
	if t.Kind == "server.failover" || t.Kind == "replication.restorePreferredPrimaries" {
		for _, o := range m.tasks {
			if o.Kind == KindDatabaseAdopt && (o.State == Pending || o.State == Running) {
				return &ExcludedError{Kind: t.Kind, Other: o.Kind}
			}
		}
		return nil
	}
	if db := AdoptDatabaseOf(t.Kind, t.SubjectType, t.SubjectID); db != "" {
		for _, o := range m.tasks {
			if o.Kind == KindDatabaseAdopt && o.SubjectID == db && o.State.Active() {
				return &ExcludedError{Kind: t.Kind, Other: o.Kind}
			}
		}
	}
	return nil
}
