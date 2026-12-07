// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"encoding/json"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The scenarios of the exclusion rules run against the memory store alone, with no PostgreSQL: the accepted and refused decisions of every scenario must be the
// ones that the scenario table states (the comparison with the trigger of migration 0055, and the codes, are in TestP23ExclusionTriggerMatchesTheMemoryStore).
func TestP23ScenariosOnTheMemoryStoreAlone(t *testing.T) {
	for _, sc := range p23Scenarios {
		t.Run(sc.name, func(t *testing.T) {
			runScenario(t, &memUnderTest{task.NewMemStore()}, sc.ops, false)
		})
	}
}

// The delete of a snapshot and a task that uses the same snapshot exclude each other, in both orders; another snapshot, and a delete beside a snapshot that is only
// created, do not.
func TestP23SnapshotDeleteAndUseExcludeEachOtherOnTheMemoryStore(t *testing.T) {
	cases := []struct {
		name       string
		first, sec op
		refused    bool
	}{
		{"database delete after a going back to it", create("database.snapshot.revert", "database/a", `{"database":"a","snapshot":"7"}`, ""), create("database.snapshot.delete", "database/b", `{"database":"b","snapshot":"7"}`, ""), true},
		{"going back after the delete of the same snapshot", create("database.snapshot.delete", "database/b", `{"database":"b","snapshot":"7"}`, ""), create("database.snapshot.revert", "database/a", `{"database":"a","snapshot":"7"}`, ""), true},
		{"database delete beside a clone from the same snapshot", create("database.clone", "database/c", `{"database":"c","source":"a","snapshot":"7"}`, ""), create("database.snapshot.delete", "database/d", `{"database":"d","snapshot":"7"}`, ""), true},
		{"database delete of another snapshot", create("database.snapshot.revert", "database/a", `{"database":"a","snapshot":"7"}`, ""), create("database.snapshot.delete", "database/b", `{"database":"b","snapshot":"8"}`, ""), false},
		{"database delete beside the creation of a snapshot", create("database.snapshot.create", "database/a", `{"database":"a","snapshot":"7"}`, ""), create("database.snapshot.delete", "database/b", `{"database":"b","snapshot":"7"}`, ""), false},
		{"table delete after a going back of a table", create("table.snapshot.revert", "table/a/public.t", `{"database":"a","snapshot":"3"}`, ""), create("table.snapshot.delete", "table/b/public.u", `{"database":"b","snapshot":"3"}`, ""), true},
		{"table going back after the table delete", create("table.snapshot.delete", "table/b/public.u", `{"database":"b","snapshot":"3"}`, ""), create("table.snapshot.revert", "table/a/public.t", `{"database":"a","snapshot":"3"}`, ""), true},
		{"table delete beside a going back of a database", create("database.snapshot.revert", "database/a", `{"database":"a","snapshot":"3"}`, ""), create("table.snapshot.delete", "table/b/public.u", `{"database":"b","snapshot":"3"}`, ""), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := &memUnderTest{task.NewMemStore()}
			if _, code, other := u.create(t, c.first); code != "" {
				t.Fatalf("the first task was refused by %s", other)
			}
			_, code, _ := u.create(t, c.sec)
			if got := code != ""; got != c.refused {
				t.Fatalf("refused = %v, want %v", got, c.refused)
			}
		})
	}
}

// A snapshot of an ordinary table closes nothing; a reference or a distributed one cuts across the groups and meets the layout tasks, in both orders.
func TestP23ClosingDependsOnTheClassOfTheTable(t *testing.T) {
	for class, closing := range map[string]bool{"ordinary": false, "": false, "reference": true, "distributed": true} {
		in, _ := json.Marshal(map[string]string{"database": "a", "tableClass": class})
		if got := task.Closing(task.KindTableSnapshotCreate, in); got != closing {
			t.Errorf("Closing(table.snapshot.create, class %q) = %v, want %v", class, got, closing)
		}
		u := &memUnderTest{task.NewMemStore()}
		u.create(t, create("rebalance", "rebalance/all", "", ""))
		_, code, _ := u.create(t, create("table.snapshot.create", "table/a/public.t", string(in), ""))
		if (code != "") != closing {
			t.Errorf("a snapshot of a %q table beside a rebalance: refused = %v, want %v", class, code != "", closing)
		}
		v := &memUnderTest{task.NewMemStore()}
		v.create(t, create("table.snapshot.create", "table/a/public.t", string(in), ""))
		_, code, _ = v.create(t, create("rebalance", "rebalance/all", "", ""))
		if (code != "") != closing {
			t.Errorf("a rebalance beside a snapshot of a %q table: refused = %v, want %v", class, code != "", closing)
		}
	}
	for _, k := range []string{task.KindTableSnapshotDelete, task.KindDatabaseSnapshotDelete} {
		if task.Closing(k, nil) {
			t.Errorf("%s must not be a closing kind", k)
		}
	}
}

// A server that is down is in no row of the layout set: its removal does not wait for a closure.
func TestP23AServerThatIsDownIsNotInTheLayoutSet(t *testing.T) {
	down := json.RawMessage(`{"serverDown":true}`)
	for _, k := range []string{"server.remove", "server.leave"} {
		if task.InLayoutSet(k, down) {
			t.Errorf("%s of a server that is down is in the layout set", k)
		}
		if !task.InLayoutSet(k, json.RawMessage(`{"serverDown":false}`)) || !task.InLayoutSet(k, nil) {
			t.Errorf("%s of a server that is up must be in the layout set", k)
		}
	}
	if !task.InLayoutSet("server.add", down) {
		t.Error("server.add is in the layout set whatever its input says")
	}
	u := &memUnderTest{task.NewMemStore()}
	u.create(t, create("database.clone", "database/b", `{"database":"b","source":"a"}`, ""))
	if _, code, other := u.create(t, create("server.remove", "server/3", `{"serverDown":true}`, "")); code != "" {
		t.Errorf("the removal of a server that is down was refused by %s", other)
	}
	if _, code, _ := u.create(t, create("server.remove", "server/4", `{"serverDown":false}`, "")); code == "" {
		t.Error("the removal of a server that is up was accepted beside a clone")
	}
}

// A paused closing task keeps the layout tasks out only while its closure row exists.
func TestP23PausedClosingTaskNeedsItsClosureRowToExclude(t *testing.T) {
	for _, closed := range []bool{false, true} {
		u := &memUnderTest{task.NewMemStore()}
		id, _, _ := u.create(t, create("database.snapshot.create", "database/a", `{"database":"a"}`, ""))
		u.setState(t, id, "paused")
		u.closure(t, id, closed)
		_, code, _ := u.create(t, create("rebalance", "rebalance/all", "", ""))
		if (code != "") != closed {
			t.Errorf("rebalance beside a paused snapshot, closure row %v: refused = %v", closed, code != "")
		}
	}
}
