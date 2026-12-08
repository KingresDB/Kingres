// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import (
	"encoding/json"
	"strings"
)

// KindDatabaseAdopt is the task that adopts an existing database (issue 59, ADR 0070).
const KindDatabaseAdopt = "database.adopt"

// The exclusion of the adoption (migration 0051; the codes KX-I59-A and KX-I59-B are KX022 and KX023):
//
//	KX-I59-A, both ways: database.adopt of a database against every task of D(db) of the same database.
//	KX-I59-B, one way (the adoption gives way): database.adopt is refused while a failover, the restore of the preferred primaries, a change of the servers, a
//	rebalance, a move of the WAL, the restore of a cluster or of an instance or an upgrade is unfinished, or the cluster is mixed. Nothing of these is ever refused
//	for an adoption, and database.adopt is not in databaseOps: it creates and drops no database.

// adoptGivesWay are the kinds that a database.adopt is refused beside, in any unfinished state (a rebalance only pending or running, as in the database).
var adoptGivesWay = map[string]bool{"server.failover": true, "replication.restorePreferredPrimaries": true, "server.add": true, "server.remove": true, "server.leave": true,
	"cluster.upgrade": true, "cluster.upgrade.image": true, "wal.move": true, "backup.restore.cluster": true, "backup.restore.instance": true}

// AdoptDatabaseOf is the database that a task of kind works in, for the kinds that the adoption of that database excludes and is excluded by (D(db): the kinds
// of a database, a table, a schema, an extension, the ledger, the partition policy, the restore of a database or a table and the transfers; a restore of a table or of a database reads its database from the plan of its input); "" for every other
// task. It is the Go form of kingres_cp.task_adopt_database of migration 0051.
func AdoptDatabaseOf(kind, subjectType, subjectID string, input json.RawMessage) string {
	in := false
	for _, p := range []string{"database.", "table.", "schema.", "extension.", "ledger.", "transfer."} {
		in = in || strings.HasPrefix(kind, p)
	}
	in = in || kind == "partition.maintain" || kind == "backup.restore.table" || kind == "backup.restore.database"
	if !in {
		return ""
	}
	// a restore of a table or of a database has the subject of the cluster: its database is in the plan of the input
	if db, _, ok := restoreRequest(kind, input); ok && db != "" {
		return db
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

// AdoptDatabaseNewOf is the new database that a restore of a database creates (plan.request.newName), "" for every other task: an adoption of that name is refused beside the
// restore as well. It is the Go form of kingres_cp.task_adopt_database_new.
func AdoptDatabaseNewOf(kind string, input json.RawMessage) string {
	if kind != "backup.restore.database" {
		return ""
	}
	_, newName, _ := restoreRequest(kind, input)
	return newName
}

// adoptExcludedLocked is the rule of the trigger of migration 0051 for a task that is about to be created.
func (m *MemStore) adoptExcludedLocked(t Task) error {
	if t.Kind == KindDatabaseAdopt {
		for _, o := range m.tasks {
			if o.State.Active() && (AdoptDatabaseOf(o.Kind, o.SubjectType, o.SubjectID, o.Input) == t.SubjectID || AdoptDatabaseNewOf(o.Kind, o.Input) == t.SubjectID) {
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
	if nb := AdoptDatabaseNewOf(t.Kind, t.Input); nb != "" {
		for _, o := range m.tasks {
			if o.Kind == KindDatabaseAdopt && o.SubjectID == nb && o.State.Active() {
				return &ExcludedError{Kind: t.Kind, Other: o.Kind}
			}
		}
	}
	if db := AdoptDatabaseOf(t.Kind, t.SubjectType, t.SubjectID, t.Input); db != "" {
		for _, o := range m.tasks {
			if o.Kind == KindDatabaseAdopt && o.SubjectID == db && o.State.Active() {
				return &ExcludedError{Kind: t.Kind, Other: o.Kind}
			}
		}
	}
	return nil
}
