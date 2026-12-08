// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// The kinds of the backup feature's first row (design 6.3), and the others that the rules name.
var (
	backupFirstRow  = []string{"backup.enable", "backup.disable", "backup.run", "backup.restorepoint", "backup.expire", "backup.verify", "backup.restore.table", "backup.restore.database"}
	backupGiveWayTo = []string{"server.add", "server.remove", "server.leave", "server.failover", "replication.restorePreferredPrimaries", "config.restart", "config.apply",
		"preload.update", "preload.check", "rebalance", "bucket.split", "schema.move", "wal.move", "cluster.upgrade", "cluster.upgrade.image", "backup.restore.cluster", "backup.restore.instance", "backup.restore.rollback"}
	neverRefused = []string{"backup.archive.abandon", "backup.repository.probe", "backup.repository.credentials", "backup.catalog.rebuild"}
)

func tk(kind string, state State, input string) Task {
	return Task{Kind: kind, State: state, Input: json.RawMessage(input)}
}

func code(kind, input string, others ...Task) string {
	c, _ := BackupExclusion(kind, json.RawMessage(input), others)
	return c
}

func TestBackupTasksGiveWay(t *testing.T) {
	for _, k := range backupFirstRow {
		for _, o := range backupGiveWayTo {
			for _, st := range []State{Pending, Running, Paused} {
				if got := code(k, `{}`, tk(o, st, `{}`)); got != "KX013" {
					t.Errorf("%s while %s is %s: %q, want KX013", k, o, st, got)
				}
			}
			for _, st := range []State{Done, Failed} {
				if got := code(k, `{}`, tk(o, st, `{}`)); got != "" {
					t.Errorf("%s while %s is %s: %q", k, o, st, got)
				}
			}
		}
		// the backup kinds of the first row do not refuse each other: one task of each subject is the engine's rule
		for _, o := range backupFirstRow {
			if got := code(k, `{}`, tk(o, Running, `{}`)); got != "" {
				t.Errorf("%s while %s runs: %q", k, o, got)
			}
		}
	}
}

// R7 (TestBackupGivesWay), the other direction: a failover, a server operation, a configuration task and a rebalance are never refused for a backup task, however
// stuck it is.
func TestNothingIsRefusedForABackupTask(t *testing.T) {
	refused := []string{"server.add", "server.remove", "server.leave", "server.failover", "replication.restorePreferredPrimaries", "config.restart", "config.apply",
		"preload.update", "preload.check", "rebalance", "bucket.split", "schema.move"}
	for _, k := range refused {
		for _, o := range backupFirstRow {
			for _, st := range []State{Pending, Running, Paused} {
				if got := code(k, `{"groups":[1]}`, tk(o, st, `{"database":"d"}`)); got != "" {
					t.Errorf("%s was refused (%s) for %s in state %s", k, got, o, st)
				}
			}
		}
	}
	// wal.move is refused for a backup that is pending or running (a move stops the instance that a backup reads), and not for a paused one
	for _, o := range []string{"backup.run", "backup.verify", "backup.restore.table", "backup.restore.database"} {
		for _, st := range []State{Pending, Running} {
			if got := code("wal.move", `{}`, tk(o, st, `{}`)); got != "KX014" {
				t.Errorf("wal.move while %s is %s: %q", o, st, got)
			}
		}
		if got := code("wal.move", `{}`, tk(o, Paused, `{}`)); got != "" {
			t.Errorf("wal.move while %s is paused: %q", o, got)
		}
	}
	for _, o := range []string{"backup.enable", "backup.disable", "backup.restorepoint", "backup.expire"} {
		if got := code("wal.move", `{}`, tk(o, Running, `{}`)); got != "" {
			t.Errorf("wal.move was refused for %s: %q", o, got)
		}
	}
}

func TestARestoreIsAlone(t *testing.T) {
	for _, k := range []string{"backup.restore.cluster", "backup.restore.instance", "backup.restore.rollback", "backup.restore.cleanup"} {
		for _, o := range append(append([]string{}, backupFirstRow...), "backup.restore.cleanup") {
			for _, st := range []State{Pending, Running, Paused} {
				if got := code(k, `{}`, tk(o, st, `{}`)); got != "KX015" {
					t.Errorf("%s while %s is %s: %q, want KX015", k, o, st, got)
				}
			}
		}
		for _, o := range backupGiveWayTo {
			want := "KX015"
			if o == "cluster.upgrade" {
				want = "" // a restore of a cluster is the exit of a failed upgrade of the package run (design 6.3); the image run has none (KX015, as in the migration)
			}
			if got := code(k, `{}`, tk(o, Paused, `{}`)); got != want {
				t.Errorf("%s while %s is paused: %q, want %q", k, o, got, want)
			}
		}
		for _, o := range neverRefused {
			if got := code(k, `{}`, tk(o, Running, `{}`)); got != "" {
				t.Errorf("%s was refused for %s: %q", k, o, got)
			}
		}
	}
}

func TestOperationsAreRefusedWhileARestoreIsUnfinished(t *testing.T) {
	fenced := []string{"server.add", "server.remove", "server.leave", "config.restart", "config.apply", "preload.update", "preload.check", "rebalance", "bucket.split", "schema.move", "wal.move",
		"cluster.upgrade", "cluster.upgrade.image"} // an upgrade never starts beside a restore (H3b of the audit)
	for _, k := range fenced {
		for _, o := range []string{"backup.restore.cluster", "backup.restore.instance", "backup.restore.rollback"} {
			for _, st := range []State{Pending, Running, Paused} {
				if got := code(k, `{}`, tk(o, st, `{"groupId":1}`)); got != "KX014" {
					t.Errorf("%s while %s is %s: %q, want KX014", k, o, st, got)
				}
			}
			if got := code(k, `{}`, tk(o, Done, `{}`)); got != "" {
				t.Errorf("%s after %s ended: %q", k, o, got)
			}
		}
		// a table restore or a verification does not fence them (only wal.move cares)
		if k != "wal.move" {
			if got := code(k, `{}`, tk("backup.restore.table", Running, `{}`)); got != "" {
				t.Errorf("%s was refused for a table restore: %q", k, got)
			}
		}
	}
}

func TestAFailoverIsRefusedOnlyForTheGroupOfARestore(t *testing.T) {
	for _, k := range []string{"server.failover", "replication.restorePreferredPrimaries"} {
		// a cluster restore fences every group, but only while it runs: a paused one does not hold a failover
		if got := code(k, `{"groups":[3]}`, tk("backup.restore.cluster", Running, `{}`)); got != "KX016" {
			t.Errorf("%s during a cluster restore: %q", k, got)
		}
		if got := code(k, `{"groups":[3]}`, tk("backup.restore.cluster", Pending, `{}`)); got != "KX016" {
			t.Errorf("%s while a cluster restore is pending: %q", k, got)
		}
		if got := code(k, `{"groups":[3]}`, tk("backup.restore.cluster", Paused, `{}`)); got != "" {
			t.Errorf("%s while a cluster restore is paused: %q", k, got)
		}
		// an instance restore fences its own group only
		inst := tk("backup.restore.instance", Running, `{"groupId":2}`)
		if got := code(k, `{"groups":[1,3]}`, inst); got != "" {
			t.Errorf("%s of other groups during an instance restore of group 2: %q", k, got)
		}
		if got := code(k, `{"groups":[1,2]}`, inst); got != "KX016" {
			t.Errorf("%s of group 2 during an instance restore of group 2: %q", k, got)
		}
		// a failover that names no group may touch every group; so does a restore that names none: the refusal errs on the side of the restore
		for _, in := range []string{`{}`, `{"groups":[]}`} {
			if got := code(k, in, inst); got != "KX016" {
				t.Errorf("%s with input %s during an instance restore: %q", k, in, got)
			}
		}
		if got := code(k, `{"groups":[1]}`, tk("backup.restore.instance", Running, `{}`)); got != "KX016" {
			t.Errorf("%s during an instance restore that names no group: %q", k, got)
		}
		// never refused for the other kinds of the feature
		for _, o := range append(append([]string{}, backupFirstRow...), neverRefused...) {
			if got := code(k, `{"groups":[2]}`, tk(o, Running, `{"groupId":2}`)); got != "" {
				t.Errorf("%s was refused for %s: %q", k, o, got)
			}
		}
	}
}

func TestTheEmergencyExitIsNeverRefused(t *testing.T) {
	all := append(append(append([]string{}, backupFirstRow...), backupGiveWayTo...), "backup.restore.cleanup", "backup.archive.abandon")
	for _, k := range neverRefused {
		for _, o := range all {
			for _, st := range []State{Pending, Running, Paused} {
				if got := code(k, `{"groups":[1]}`, tk(o, st, `{"groupId":1}`)); got != "" {
					t.Errorf("%s was refused (%s) while %s is %s", k, got, o, st)
				}
			}
		}
	}
}

func TestMemStoreEnforcesTheBackupRules(t *testing.T) {
	ctx := context.Background()
	m := NewMemStore()
	create := func(kind, subject, input string) (Task, error) {
		return m.Create(ctx, Task{Kind: kind, SubjectType: "x", SubjectID: subject, Input: json.RawMessage(input), State: Pending})
	}
	if _, err := create("backup.run", "a", `{}`); err != nil {
		t.Fatal(err)
	}
	// a failover is not refused for a backup
	fo, err := create("server.failover", "b", `{"groups":[1]}`)
	if err != nil {
		t.Fatalf("a failover during a backup: %v", err)
	}
	// but a second backup task is refused while the failover is unfinished, with the code the contract maps
	var x *ExcludedError
	if _, err := create("backup.expire", "c", `{}`); !errors.As(err, &x) || x.Other != "server.failover" {
		t.Fatalf("expire during a failover: %v", err)
	}
	if p := x.Problem(); p == nil || p.Detail == "" {
		t.Fatalf("no problem for the refusal: %+v", p)
	}
	_ = fo
	if _, err := create("backup.restore.cluster", "d", `{}`); !errors.As(err, &x) {
		t.Fatalf("a restore beside a backup and a failover: %v", err)
	}
}

func TestExclusionCodesOfTheBackupFeatureAreRecognised(t *testing.T) {
	for _, c := range []string{"KX010", "KX011", "KX012", "KX013", "KX014", "KX015", "KX016", "KX017"} {
		if !IsExclusionCode(c) {
			t.Errorf("%s", c)
		}
	}
	for _, c := range []string{"KX000", "KX17", "KXabc", "XX013", ""} {
		if IsExclusionCode(c) {
			t.Errorf("%s is not an exclusion code", c)
		}
	}
}

func TestARollbackIsRefusedBesideAnyOtherTaskButIsAloneInItsOwnKind(t *testing.T) {
	// a rollback refuses the tasks that a cluster restore refuses (KX013, KX014, KX016) and is refused beside a running restore (H2 of the review of phase 22)
	for _, st := range []State{Pending, Running} {
		if got := code("backup.restore.instance", `{}`, tk("backup.restore.rollback", st, `{}`)); got != "KX015" {
			t.Errorf("a restore while a rollback is %s: %q", st, got)
		}
		if got := code("server.failover", `{"groups":[1]}`, tk("backup.restore.rollback", st, `{}`)); got != "KX016" {
			t.Errorf("a failover while a rollback is %s: %q", st, got)
		}
	}
	if got := code("backup.restore.rollback", `{}`, tk("backup.restore.instance", Running, `{}`)); got != "KX015" {
		t.Errorf("a rollback while a restore runs: %q", got)
	}
	if got := code("backup.restore.rollback", `{}`, tk("backup.restore.instance", Failed, `{}`)); got != "" {
		t.Errorf("a rollback after the restore task was cancelled: %q", got)
	}
}

// While an upgrade has left the cluster mixed (phase 19), a backup and a restore point are refused with the target version as the detail, as the trigger of migration 0054 does;
// the restore of a cluster is the exit and is not refused by the state; with the state none nothing is refused.
func TestABackupIsRefusedWhileTheClusterIsMixed(t *testing.T) {
	st := NewMemStore()
	st.SetUpgradeState("mixed", "1.2.3")
	for _, kind := range []string{"backup.run", "backup.restorepoint"} {
		_, err := st.Create(context.Background(), Task{Kind: kind, State: Pending, SubjectType: "cluster", SubjectID: kind, Input: json.RawMessage(`{}`)})
		var x *ExcludedError
		if !errors.As(err, &x) || x.Other != "1.2.3" {
			t.Errorf("%s while mixed: %v", kind, err)
		}
	}
	for _, kind := range []string{"backup.expire", "backup.restore.cluster"} {
		st = NewMemStore()
		st.SetUpgradeState("mixed", "1.2.3")
		if _, err := st.Create(context.Background(), Task{Kind: kind, State: Pending, SubjectType: "cluster", SubjectID: kind, Input: json.RawMessage(`{}`)}); err != nil {
			t.Errorf("%s while mixed: %v", kind, err)
		}
	}
	st = NewMemStore()
	st.SetUpgradeState("none", "")
	if _, err := st.Create(context.Background(), Task{Kind: "backup.run", State: Pending, SubjectType: "cluster", SubjectID: "x", Input: json.RawMessage(`{}`)}); err != nil {
		t.Errorf("a backup with the state none: %v", err)
	}
}

// KX010 (migration 0052): the kinds of phases 22 and 23 that are not on the allow-list of phase 19 are refused while the cluster is mixed, with the target as the detail; the
// cluster, instance and rollback restores (the exit) and the tasks that change no data are not (M1 of the audit).
func TestTheNewKindsAreRefusedWhileTheClusterIsMixed(t *testing.T) {
	refused := []string{"database.clone", "database.snapshot.create", "database.snapshot.revert", "database.snapshot.delete", "table.snapshot.create",
		"table.snapshot.revert", "table.snapshot.delete", "backup.restore.table", "backup.restore.database", "backup.verify", "backup.enable"}
	allowed := []string{"database.reopen", "backup.restore.cluster", "backup.restore.instance", "backup.restore.rollback", "backup.disable", "backup.expire", "backup.repository.probe"}
	for want, kinds := range map[bool][]string{true: refused, false: allowed} {
		for _, kind := range kinds {
			st := NewMemStore()
			st.SetUpgradeState("mixed", "1.2.3")
			_, err := st.Create(context.Background(), Task{Kind: kind, State: Pending, SubjectType: "cluster", SubjectID: kind, Input: json.RawMessage(`{}`)})
			var x *ExcludedError
			if got := errors.As(err, &x) && x.Other == "1.2.3"; got != want {
				t.Errorf("%s while mixed: refused %v, want %v (%v)", kind, got, want, err)
			}
		}
	}
}
