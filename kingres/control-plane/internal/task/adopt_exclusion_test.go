// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// adoptExclusionCases runs the rules of migration 0051 (the codes KX-I59-A and KX-I59-B are KX022 and KX023) against a store: the in-process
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

		// a restore of a table or of a database has the subject of the cluster; its database is in the plan of its input (H2 of the audit of 2026-12-08)
		for _, kind := range []string{"backup.restore.table", "backup.restore.database"} {
			in := []byte(`{"restoreId":1,"plan":{"request":{"kind":"table","database":"shop","table":"public.t"}}}`)
			other, err := st.Create(ctx, task.Task{State: task.Pending, Kind: kind, SubjectType: "cluster", SubjectID: "backup-restore", Input: in, CreatedAt: time.Now().UTC(), CreatedBy: "u"})
			if err != nil {
				t.Fatalf("%s: %v", kind, err)
			}
			_, err = create(task.KindDatabaseAdopt, "database", "shop")
			refused("an adoption of the database of "+kind, err, kind)
			if a, err := create(task.KindDatabaseAdopt, "database", "other"); err != nil {
				t.Errorf("an adoption of another database beside %s: %v", kind, err)
			} else {
				end(a)
			}
			end(other)
			a, err := create(task.KindDatabaseAdopt, "database", "shop")
			if err != nil {
				t.Fatalf("an adoption with nothing beside it: %v", err)
			}
			_, err = st.Create(ctx, task.Task{State: task.Pending, Kind: kind, SubjectType: "cluster", SubjectID: "backup-restore", Input: in, CreatedAt: time.Now().UTC(), CreatedBy: "u"})
			refused(kind+" beside an adoption of its database", err, task.KindDatabaseAdopt)
			end(a)
		}
		// the new database of a restore of a database is the database of the restore too: an adoption of that name is refused beside it, and the restore beside the adoption
		{
			in := []byte(`{"restoreId":2,"plan":{"request":{"kind":"database","database":"shop","newName":"copy"}}}`)
			mk := func() (task.Task, error) {
				return st.Create(ctx, task.Task{State: task.Pending, Kind: "backup.restore.database", SubjectType: "cluster", SubjectID: "backup-restore", Input: in, CreatedAt: time.Now().UTC(), CreatedBy: "u"})
			}
			r, err := mk()
			if err != nil {
				t.Fatal(err)
			}
			_, err = create(task.KindDatabaseAdopt, "database", "copy")
			refused("an adoption of the new database of a restore", err, "backup.restore.database")
			end(r)
			a, err := create(task.KindDatabaseAdopt, "database", "copy")
			if err != nil {
				t.Fatalf("an adoption of copy with nothing beside it: %v", err)
			}
			_, err = mk()
			refused("a restore of a database into a database that is being adopted", err, task.KindDatabaseAdopt)
			end(a)
		}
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
	for _, k := range []string{"server.failover", "replication.restorePreferredPrimaries", "server.add", "server.remove", "server.leave", "cluster.upgrade", "cluster.upgrade.image", "wal.move",
		"backup.restore.cluster", "backup.restore.instance", "rebalance"} {
		o, err := create(k, "cluster", "g"+k)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		_, err = create(task.KindDatabaseAdopt, "database", "shop")
		refused("an adoption beside "+k, err, k)
		end(o)
	}
	// the other way round: an adoption is never the reason for refusing these (a failover above all)
	a, err := create(task.KindDatabaseAdopt, "database", "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"server.failover", "replication.restorePreferredPrimaries", "rebalance", "server.add", "server.remove", "server.leave", "wal.move", "cluster.upgrade", "cluster.upgrade.image"} {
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
	for _, c := range []struct {
		kind, stype, sid, want string
		input                  json.RawMessage
	}{
		{"database.create", "database", "a", "a", nil}, {"table.alter", "table", "a/public.t", "a", nil}, {"schema.move", "schema", "a/s", "a", nil},
		{"extension.remove", "extension", "a/x", "a", nil}, {"ledger.verify", "ledgerVerification", "a", "a", nil}, {"ledger.key.rotate", "cluster", "k", "", nil},
		{"rebalance", "cluster", "r", "", nil}, {"backup.restore.database", "database", "a", "a", nil}, {"transfer.clone", "database", "a", "a", nil}, {"partition.maintain", "table", "a/s.t", "a", nil},
		// a restore has the subject of the cluster; the database is in the plan of its input
		{"backup.restore.table", "cluster", "backup-restore", "shop", json.RawMessage(`{"plan":{"request":{"kind":"table","database":"shop","table":"public.t"}}}`)},
		{"backup.restore.database", "cluster", "backup-restore", "shop", json.RawMessage(`{"plan":{"request":{"kind":"database","database":"shop","newName":"copy"}}}`)},
		{"backup.restore.table", "cluster", "backup-restore", "", json.RawMessage(`{}`)},
	} {
		if got := task.AdoptDatabaseOf(c.kind, c.stype, c.sid, c.input); got != c.want {
			t.Errorf("%s %s %s: %q, want %q", c.kind, c.stype, c.sid, got, c.want)
		}
	}
}
