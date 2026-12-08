// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import (
	"encoding/json"
	"sort"
	"strings"
)

// The exclusion rules of clone and snapshot (phase 23, design/clone-snapshot-phase23.md section 5.4), as the migration 0055_p23_clone_snapshot.sql states them in
// SQL (task_databases, p23_closing, p23_layout_set, p23_acts_in_database, task_exclusion_p23). The functions here are the memory store's copy of the same rules and are
// checked against the database trigger by a test that runs both on the same sequences; a change of one is a change of the other.

// Task kinds of phase 23.
const (
	KindDatabaseClone          = "database.clone"
	KindDatabaseReopen         = "database.reopen"
	KindDatabaseSnapshotCreate = "database.snapshot.create"
	KindDatabaseSnapshotDelete = "database.snapshot.delete"
	KindDatabaseSnapshotRevert = "database.snapshot.revert"
	KindTableSnapshotCreate    = "table.snapshot.create"
	KindTableSnapshotDelete    = "table.snapshot.delete"
	KindTableSnapshotRevert    = "table.snapshot.revert"
)

// Exclusion codes of phase 23: the placeholders KX-P23-A, KX-P23-B and KX-P23-C of the integration plan, numbered as that plan assigns them.
const (
	// CodeClosureAgainstLayout is KX017: a closing task refused by a task of the layout set.
	CodeClosureAgainstLayout = "KX017"
	// CodeLayoutAgainstClosure is KX018: a task of the layout set refused by a closing task.
	CodeLayoutAgainstClosure = "KX018"
	// CodeSameDatabase is KX019: a task refused because another one acts in the same database.
	CodeSameDatabase = "KX019"
)

// actsInDatabase are the kinds that act in a database or in a table of it (D(db) of the design). The snapshot deletes are not in the set: they are related only to the
// going back and the clone that use the snapshot.
var actsInDatabase = map[string]bool{
	"database.create": true, "database.update": true, "database.drop": true, "database.approximateAggregates": true, "database.export": true, "database.import": true,
	KindDatabaseClone: true, KindDatabaseReopen: true, KindDatabaseSnapshotCreate: true, KindDatabaseSnapshotRevert: true,
	"table.distribute": true, "table.undistribute": true, "table.alter": true, "table.partition": true, "table.setStorage": true, "table.export": true, "table.import": true,
	KindTableSnapshotCreate: true, KindTableSnapshotRevert: true,
	"extension.install": true, "extension.update": true, "extension.remove": true, "partition.maintain": true,
	"ledger.verify": true, "ledger.bundle.create": true, "ledger.epoch.start": true, "ledger.upgrade": true,
	"backup.restore.table": true, "backup.restore.database": true, "database.adopt": true,
	"atomicVisibility.setMode": true, // phase 8: the mode of one database (input field database); a closure or a copy of it does not run beside it
}

// layoutSet are the kinds of S: the tasks that change the layout, stop or change instances, or take a cluster-wide state.
var layoutSet = map[string]bool{
	"rebalance": true, "server.add": true, "server.remove": true, "server.leave": true, "schema.distribute": true, "schema.move": true, "schema.undistribute": true,
	"bucket.split": true, "table.distribute": true, "table.undistribute": true, "table.alter": true, "table.partition": true, "database.import": true,
	"cluster.upgrade": true, "cluster.upgrade.image": true, "wal.move": true, "backup.run": true, "backup.verify": true, "backup.restore.cluster": true, "backup.restore.instance": true, "backup.restore.rollback": true,
}

// ActsInDatabase says whether a task of the kind acts in a database (D(db)).
func ActsInDatabase(kind string) bool {
	return actsInDatabase[kind] || strings.HasPrefix(kind, "transfer.")
}

// InLayoutSet says whether a task of the kind with the input is in S. server.remove and server.leave of a server that is down (the input field serverDown) are in
// no row: a closure does not depend on a server that has no instance running.
func InLayoutSet(kind string, input json.RawMessage) bool {
	if (kind == "server.remove" || kind == "server.leave") && inputString(input, "serverDown") == "true" {
		return false
	}
	return layoutSet[kind]
}

// Closing says whether a task closes a database or cuts a distributed table: the kinds that the layout tasks must not meet. A snapshot of an ordinary table closes nothing.
func Closing(kind string, input json.RawMessage) bool {
	switch kind {
	case KindDatabaseClone, KindDatabaseReopen, KindDatabaseSnapshotCreate, KindDatabaseSnapshotRevert, KindTableSnapshotRevert:
		return true
	case KindTableSnapshotCreate:
		c := inputString(input, "tableClass")
		return c == "distributed" || c == "reference"
	}
	return false
}

// inputString returns the string value of a top-level field of a task input, or "" when it is missing, null or not a string. A number or a bool is returned in its
// JSON text, as the operator ->> of the database does.
func inputString(input json.RawMessage, field string) string {
	var m map[string]json.RawMessage
	if len(input) == 0 || json.Unmarshal(input, &m) != nil {
		return ""
	}
	raw, ok := m[field]
	if !ok || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// restoreRequest reads plan.request of the input of a restore of a table or of a database (jobs.RestoreInput): the restore has the subject of the cluster, so the database it
// loads into is only in the plan. ok is false for every other kind and for an input that holds no plan.
func restoreRequest(kind string, input json.RawMessage) (database, newName string, ok bool) {
	if kind != "backup.restore.table" && kind != "backup.restore.database" {
		return "", "", false
	}
	var in struct {
		Plan struct {
			Request struct {
				Database string `json:"database"`
				NewName  string `json:"newName"`
			} `json:"request"`
		} `json:"plan"`
	}
	if json.Unmarshal(input, &in) != nil {
		return "", "", false
	}
	return in.Plan.Request.Database, in.Plan.Request.NewName, true
}

// TaskDatabases returns the databases a task acts in, sorted and without duplicates: the one of its subject (a database or a transfer: the id; a table or an extension:
// the first part of the id, "<db>/..."), the fields database and source of its input, and for a restore of a table or of a database the database and the new name in the plan of
// its input (the restore has the subject of the cluster). It is kingres_cp.task_databases(task).
func TaskDatabases(t Task) []string {
	set := map[string]bool{}
	switch t.SubjectType {
	case "database", "transfer":
		set[t.SubjectID] = true
	case "table", "extension":
		set[strings.SplitN(t.SubjectID, "/", 2)[0]] = true
	}
	set[inputString(t.Input, "database")] = true
	set[inputString(t.Input, "source")] = true
	if db, newName, ok := restoreRequest(t.Kind, t.Input); ok {
		set[db] = true
		if t.Kind == "backup.restore.database" {
			set[newName] = true
		}
	}
	delete(set, "")
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

func sharesDatabase(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

// SetClosure tells the memory store that a database closure row of the task exists (or not): the part of rule (b) of section 5.4, that a paused closing task
// refuses a task of the layout set only while its closure row exists. The database store reads kingres_cp.db_closure.
func (m *MemStore) SetClosure(taskID int64, closed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closures == nil {
		m.closures = map[int64]bool{}
	}
	m.closures[taskID] = closed
}

// excludedP23Locked is task_exclusion_p23 for a task about to be created.
func (m *MemStore) excludedP23Locked(n Task) error {
	closing := Closing(n.Kind, n.Input)
	dbs := TaskDatabases(n)
	if closing {
		for _, o := range m.tasks {
			if o.State.Active() && InLayoutSet(o.Kind, o.Input) {
				return &ExcludedError{Kind: n.Kind, Other: o.Kind}
			}
		}
	}
	if InLayoutSet(n.Kind, n.Input) {
		for _, o := range m.tasks {
			if !Closing(o.Kind, o.Input) {
				continue
			}
			if o.State == Pending || o.State == Running || (o.State == Paused && m.closures[o.ID]) {
				return &ExcludedError{Kind: n.Kind, Other: o.Kind}
			}
		}
	}
	if len(dbs) > 0 && (closing || ActsInDatabase(n.Kind)) {
		for _, o := range m.tasks {
			if !o.State.Active() || !sharesDatabase(dbs, TaskDatabases(*o)) {
				continue
			}
			if (closing && ActsInDatabase(o.Kind)) || (!closing && Closing(o.Kind, o.Input)) {
				return &ExcludedError{Kind: n.Kind, Other: o.Kind}
			}
		}
	}
	if snap := inputString(n.Input, "snapshot"); snap != "" {
		for _, o := range m.tasks {
			if !o.State.Active() || inputString(o.Input, "snapshot") != snap {
				continue
			}
			if snapshotPair(n.Kind, o.Kind) || snapshotPair(o.Kind, n.Kind) {
				return &ExcludedError{Kind: n.Kind, Other: o.Kind}
			}
		}
	}
	return nil
}

// snapshotPair says whether del is the delete of a snapshot and use a task that uses it.
func snapshotPair(del, use string) bool {
	switch del {
	case KindDatabaseSnapshotDelete:
		return use == KindDatabaseSnapshotRevert || use == KindDatabaseClone
	case KindTableSnapshotDelete:
		return use == KindTableSnapshotRevert
	}
	return false
}
