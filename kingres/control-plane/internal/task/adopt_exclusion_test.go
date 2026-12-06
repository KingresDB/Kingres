// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// adoptExclusionCases runs the rules of migration 0990 (placeholder number; the codes KX-I59-A and KX-I59-B are placeholders) against a store: the in-process
// store and the trigger of the system database must give the same answers.
func adoptExclusionCases(t *testing.T, st task.Store, setUpgrade func(state, target string)) {
	t.Helper()
	ctx := context.Background()
	n := 0
	create := func(kind, stype, sid string) (task.Task, error) {
		n++
		return st.Create(ctx, task.Task{State: task.Pending, Kind: kind, SubjectType: stype, SubjectID: sid, Input: []byte(`{}`), CreatedAt: time.Now().UTC(), CreatedBy: "u"})
	}
	end := func(tk task.Task) {
		t.Helper()
		if err := st.RequestCancel(ctx, tk.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what string, err error, other string) {
		t.Helper()
		var x *task.ExcludedError
		if errors.Is(err, task.ErrSubjectBusy) {
			return // the same subject is refused by the one task per subject, whatever the rule says
		}
		if !errors.As(err, &x) || x.Other != other {
			t.Errorf("%s: want a refusal beside %q, got %v", what, other, err)
		}
	}

	// KX-I59-A, both ways, for the same database only
	for _, c := range []struct{ kind, stype, sid string }{
		{"database.approximateAggregates", "database", "shop"}, {"table.alter", "table", "shop/public.t"}, {"schema.move", "schema", "shop/s"},
		{"extension.install", "extension", "shop/pgvector"}, {"partition.maintain", "table", "shop/public.t"}, {"ledger.upgrade", "database", "shop"},
		{"ledger.verify", "ledgerVerification", "shop"}, {"database.export", "database", "shop"},
	} {
		other, err := create(c.kind, c.stype, c.sid)
		if err != nil {
			t.Fatalf("%s: %v", c.kind, err)
		}
		_, err = create(task.KindDatabaseAdopt, "database", "shop")
		refused("an adoption beside "+c.kind, err, c.kind)
		end(other)
		a, err := create(task.KindDatabaseAdopt, "database", "shop")
		if err != nil {
			t.Fatalf("an adoption with nothing beside it: %v", err)
		}
		_, err = create(c.kind, c.stype, c.sid)
		refused(c.kind+" beside an adoption", err, task.KindDatabaseAdopt)
		// another database is not touched in either direction
		o2, err := create(c.kind, c.stype, "other"+c.sid[len("shop"):])
		if err != nil {
			t.Errorf("%s of another database beside an adoption: %v", c.kind, err)
		} else {
			end(o2)
		}
		end(a)
	}
	// a task that is not of D(db) is no business of the adoption
	for _, k := range []string{"ledger.key.rotate", "config.apply", "instance.restart"} {
		a, err := create(task.KindDatabaseAdopt, "database", "shop")
		if err != nil {
			t.Fatal(err)
		}
		o, err := create(k, "cluster", "x"+k)
		if err != nil {
			t.Errorf("%s beside an adoption: %v", k, err)
		} else {
			end(o)
		}
		end(a)
	}

	// KX-I59-B, one way: the adoption gives way, and nothing is refused for it
	for _, k := range []string{"server.failover", "replication.restorePreferredPrimaries", "server.add", "server.remove", "server.leave", "cluster.upgrade", "wal.move",
		"backup.restore.cluster", "backup.restore.instance", "rebalance"} {
		o, err := create(k, "cluster", "g"+k)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		_, err = create(task.KindDatabaseAdopt, "database", "shop")
		refused("an adoption beside "+k, err, k)
		end(o)
	}
	// the other way round: a failover and the restore of the preferred primaries are refused while an adoption is pending or running (KX-I59-C, review
	// 2026-12-06); the other kinds are not refused for an adoption
	a, err := create(task.KindDatabaseAdopt, "database", "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"server.failover", "replication.restorePreferredPrimaries"} {
		_, err := create(k, "cluster", "h"+k)
		refused(k+" beside an adoption", err, task.KindDatabaseAdopt)
	}
	for _, k := range []string{"rebalance", "server.add", "server.remove", "server.leave", "wal.move", "cluster.upgrade"} {
		o, err := create(k, "cluster", "h"+k)
		if err != nil {
			t.Errorf("%s was refused beside an adoption: %v", k, err)
			continue
		}
		end(o)
	}
	end(a)

	// the state mixed refuses the adoption, with the target as the detail
	setUpgrade("mixed", "0.4.0")
	_, err = create(task.KindDatabaseAdopt, "database", "shop")
	refused("an adoption in the state mixed", err, "0.4.0")
	var x *task.ExcludedError
	if errors.As(err, &x) && x.Problem().Code != "cluster_upgrade_in_progress" {
		t.Errorf("an adoption in the state mixed is %s", x.Problem().Code)
	}
	setUpgrade("none", "")
	if a, err := create(task.KindDatabaseAdopt, "database", "shop"); err != nil {
		t.Errorf("an adoption after the state mixed ended: %v", err)
	} else {
		end(a)
	}
}

func TestMemStoreAdoptionExclusion(t *testing.T) {
	m := task.NewMemStore()
	adoptExclusionCases(t, m, m.SetUpgradeState)
}

func TestAdoptDatabaseOf(t *testing.T) {
	for _, c := range []struct{ kind, stype, sid, want string }{
		{"database.create", "database", "a", "a"}, {"table.alter", "table", "a/public.t", "a"}, {"schema.move", "schema", "a/s", "a"},
		{"extension.remove", "extension", "a/x", "a"}, {"ledger.verify", "ledgerVerification", "a", "a"}, {"ledger.key.rotate", "cluster", "k", ""},
		{"rebalance", "cluster", "r", ""}, {"backup.restore.database", "database", "a", "a"}, {"transfer.clone", "database", "a", "a"}, {"partition.maintain", "table", "a/s.t", "a"},
	} {
		if got := task.AdoptDatabaseOf(c.kind, c.stype, c.sid); got != c.want {
			t.Errorf("%s %s %s: %q, want %q", c.kind, c.stype, c.sid, got, c.want)
		}
	}
}
