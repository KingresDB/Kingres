// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"slices"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The record of the old primary that became a standby names directory 1; every other record names the standby
// directory of the group, as store.ensure writes it. Group 1 runs on "a" and its home server is "b".
func fixedRecords(second string) []Record {
	rec := func(id int64, server string, dir int) Record {
		return Record{ID: id, Group: 1, Server: server, PrimaryServer: "a", InstanceID: dir, State: stateReady}
	}
	return []Record{rec(1, "b", 1), rec(2, second, instance.StandbyDirID(1))}
}

var fixedTopology = topology{ring: []Server{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}, groups: []groupInfo{{ID: 1, Primary: "a", Port: 5432}}}

func entryServers(es []Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Server)
	}
	return out
}

// The configured count is met by dropping another standby, on whatever server it is; only a count of none leaves the
// fixed one as the standby that is one too many.
func TestAFixedStandbyIsCountedFirst(t *testing.T) {
	for _, second := range []string{"c", "d"} {
		for replicas, want := range map[int][]string{2: nil, 1: {second}, 0: {second}} {
			w := (&Leader{}).diff(fixedTopology, fixedRecords(second), replicas)
			if got := entryServers(w.Remove); !slices.Equal(got, want) || len(w.Add) != 0 {
				t.Errorf("replicas %d, second on %s: removes %v (want %v), adds %v", replicas, second, got, want, entryServers(w.Add))
			}
		}
	}
	// With no record on "b" the count is met without it; with the fixed record alone nothing is added for one replica.
	if w := (&Leader{}).diff(fixedTopology, fixedRecords("c")[:1], 1); len(w.Add)+len(w.Remove) != 0 {
		t.Errorf("one fixed standby and one replica: %+v", w)
	}
}

// A drain does not remove the fixed standby and does not count it; a server that left the cluster loses its record.
func TestAFixedStandbyOnADrainedOrRemovedServer(t *testing.T) {
	drained := topology{ring: []Server{{ID: "a"}, {ID: "c"}, {ID: "d"}}, groups: fixedTopology.groups, drained: []string{"b"}}
	w := (&Leader{}).diff(drained, fixedRecords("c"), 2)
	if len(w.Remove) != 0 || len(w.Add) != 1 || w.Add[0].Server != "d" {
		t.Errorf("drain: removes %v adds %v", entryServers(w.Remove), entryServers(w.Add))
	}
	gone := topology{ring: []Server{{ID: "a"}, {ID: "c"}, {ID: "d"}}, groups: fixedTopology.groups}
	if got := entryServers((&Leader{}).diff(gone, fixedRecords("c"), 1).Remove); !slices.Equal(got, []string{"b"}) {
		t.Errorf("server gone: removes %v", got)
	}
}

// The standby that is one too many is not a synchronous one.
func TestAStandbyThatIsOneTooManyIsNotNamed(t *testing.T) {
	a := &Agent{}
	e := Entry{ID: 1, Generation: 1, CatalogNode: 3}
	if !a.plannedForList(e, nil, false) || !isMember(e) {
		t.Fatal("an ordinary standby is not planned for the list")
	}
	e.Async = true
	if a.plannedForList(e, nil, false) || isMember(e) {
		t.Error("the extra standby is planned for the list or counted for the alert")
	}
}

// A record that an earlier release left in "removing" for the standby in the first instance goes back to work; the
// record of an old primary that was given up does not. The plan marks the extra standby as asynchronous.
func TestARemovingRecordOfAFixedStandbyIsKept(t *testing.T) {
	ctx := context.Background()
	c, l := systemDB(t)
	insertOld(t, c, 1, 1, "b", stateRemoving, false, 0)
	insertOld(t, c, 2, 2, "b", stateRemoving, true, 0)
	recs, err := l.st.list(ctx)
	if err != nil {
		t.Fatal(err)
	}
	top := topology{ring: fixedTopology.ring, groups: []groupInfo{{ID: 1, Primary: "a"}, {ID: 2, Primary: "a"}}}
	if err := l.keepFixed(ctx, top, recs); err != nil {
		t.Fatal(err)
	}
	got, err := l.st.list(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state := map[int64]string{}
	for _, r := range got {
		state[r.ID] = r.State
	}
	if state[1] != stateRebuilding || state[2] != stateRemoving {
		t.Errorf("states %v", state)
	}
}

// A drain waits neither for the fixed standby of the server nor for more standbys elsewhere than are asked for.
func TestADrainDoesNotWaitForAFixedStandby(t *testing.T) {
	ctx := context.Background()
	c, l := systemDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA IF NOT EXISTS kingres`)
	exec(`CREATE TABLE kingres.node (node_id int, group_id int, host text, role text)`)
	// Group 1 runs on "a", with the fixed standby on "b" and one on "c"; group 2 runs on "c" with one standby on "d".
	exec(`INSERT INTO kingres.node VALUES (1, 1, 'a', 'primary'), (2, 1, 'b', 'standby'), (3, 1, 'c', 'standby'), (4, 2, 'c', 'primary'), (5, 2, 'd', 'standby')`)
	insertOld(t, c, 1, 1, "b", stateReady, false, 0)
	exec(`UPDATE kingres_cp.standby SET catalog_node_id = 2`)
	left := func(replicas, want int) {
		t.Helper()
		exec(`INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ('replica.default', to_jsonb($1::int))
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, replicas)
		n, err := l.DrainLeft(ctx, c, "b")
		if err != nil || n != want {
			t.Errorf("replicas %d: %d left (want %d), %v", replicas, n, want, err)
		}
	}
	left(1, 0)
	left(0, 0)
	exec(`DELETE FROM kingres.node WHERE node_id = 3`) // group 1 has no standby off "b" yet
	left(1, 1)
	left(0, 0)
}

// Also when another standby comes before it in the ring order: with the primary on "d", "a" is preferred to "b".
func TestAFixedStandbyGoesBeforeABetterPlacedOne(t *testing.T) {
	top := topology{ring: fixedTopology.ring, groups: []groupInfo{{ID: 1, Primary: "d", Port: 5432}}}
	w := (&Leader{}).diff(top, fixedRecords("a"), 1)
	if got := entryServers(w.Remove); !slices.Equal(got, []string{"a"}) || len(w.Add) != 0 {
		t.Errorf("removes %v adds %v", got, entryServers(w.Add))
	}
}
