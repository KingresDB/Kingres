// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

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

// nodes creates the catalog table of the sharding extension with the columns the leader reads. Group 1 runs on "a"
// and group 2 on "c".
func nodes(t *testing.T, c *pgx.Conn) func(sql string, args ...any) {
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA IF NOT EXISTS kingres`)
	exec(`CREATE TABLE kingres.node (node_id int, group_id int, host text, port int DEFAULT 5432, role text, is_active boolean DEFAULT true, server_group text)`)
	exec(`INSERT INTO kingres.node (node_id, group_id, host, role) VALUES (1, 1, 'a', 'primary'), (2, 1, 'b', 'standby'), (4, 2, 'c', 'primary'), (5, 2, 'a', 'standby')`)
	return exec
}

func setReplicas(exec func(string, ...any), n int) {
	exec(`INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ('replica.default', to_jsonb($1::int))
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, n)
}

// A drain waits neither for the fixed standby of the server nor for more standbys elsewhere than there are servers
// for; it does wait until the replacement is ready, also when no group has a second standby yet.
func TestADrainDoesNotWaitForAFixedStandby(t *testing.T) {
	ctx := context.Background()
	c, l := systemDB(t)
	exec := nodes(t, c)
	l.Excluded = func(context.Context) map[string]bool { return map[string]bool{"b": true} }
	insertOld(t, c, 1, 1, "b", stateReady, false, 0)
	exec(`UPDATE kingres_cp.standby SET catalog_node_id = 2`)
	insertOld(t, c, 2, 2, "a", stateReady, false, 0)
	left := func(replicas, want int) {
		t.Helper()
		setReplicas(exec, replicas)
		n, err := l.DrainLeft(ctx, c, "b")
		if err != nil || n != want {
			t.Errorf("replicas %d: %d left (want %d), %v", replicas, n, want, err)
		}
	}
	left(1, 1) // group 1 has no standby off "b" yet
	left(0, 0)
	insertOld(t, c, 3, 1, "c", stateCreating, false, 0)
	left(1, 1) // not ready
	exec(`UPDATE kingres_cp.standby SET state = 'ready' WHERE standby_id = 3`)
	left(1, 0)
	left(3, 0) // each group has as many as there are servers for
}

// The fixed standby of a drained server is still made and rebuilt, its server is told the list, and it stops
// confirming commits only when the asked number of standbys is ready elsewhere.
func TestAFixedStandbyOfADrainedServerIsStillLookedAfter(t *testing.T) {
	ctx := context.Background()
	c, l := systemDB(t)
	exec := nodes(t, c)
	l.Excluded = func(context.Context) map[string]bool { return map[string]bool{"b": true} }
	for dir, want := range map[int]bool{1: true, instance.StandbyDirID(1): false} {
		ok, err := l.stable(ctx, nil, Entry{Group: 1, Server: "b", InstanceID: dir})
		if err != nil || ok != want {
			t.Errorf("directory %d: wanted %v (want %v), %v", dir, ok, want, err)
		}
	}
	setReplicas(exec, 1)
	insertOld(t, c, 1, 1, "b", stateReady, false, 0)
	insertOld(t, c, 2, 1, "c", stateRebuilding, false, 0)
	exec(`UPDATE kingres_cp.standby SET catalog_node_id = 2`)
	async := func() map[string]bool {
		p, _, err := l.buildPlan(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, e := range p.Standbys {
			out[e.Server] = e.Async
		}
		return out
	}
	if a := async(); a["b"] {
		t.Error("the only ready standby of the group confirms no commit")
	}
	exec(`UPDATE kingres_cp.standby SET state = 'ready' WHERE standby_id = 2`)
	if a := async(); !a["b"] || a["c"] {
		t.Errorf("asynchronous: %v", a)
	}
	p, top, err := l.buildPlan(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if told := top.told(p.Standbys); !slices.Contains(told, "b") {
		t.Errorf("told %v", told)
	}
}

// One too many goes only when as many ready standbys as are asked for stay.
func TestAReadyStandbyStaysUntilEnoughOthersAreReady(t *testing.T) {
	recs := func(fixedState, otherState string) []Record {
		r := fixedRecords("c")
		r[0].State, r[1].State = fixedState, otherState
		return r
	}
	check := func(name string, l *Leader, rs []Record, replicas int, want ...string) {
		t.Helper()
		if got := entryServers(l.diff(fixedTopology, rs, replicas).Remove); !slices.Equal(got, want) {
			t.Errorf("%s: removes %v (want %v)", name, got, want)
		}
	}
	check("fixed one rebuilding", &Leader{}, recs(stateRebuilding, stateReady), 1)
	check("fixed one on a dead server", &Leader{Dead: func(s string) bool { return s == "b" }}, recs(stateReady, stateReady), 1)
	check("fixed one ready again", &Leader{}, recs(stateReady, stateReady), 1, "c")
	check("none asked", &Leader{}, recs(stateRebuilding, stateReady), 0, "c")
	// Without a fixed standby: the preferred one is not ready, the other is.
	plain := []Record{{ID: 1, Group: 1, Server: "b", PrimaryServer: "a", InstanceID: instance.StandbyDirID(1), State: stateRebuilding},
		{ID: 2, Group: 1, Server: "c", PrimaryServer: "a", InstanceID: instance.StandbyDirID(1), State: stateReady}}
	check("preferred one rebuilding", &Leader{}, plain, 1)
}

// A record of the first instance on the server that runs the primary of the group is not a fixed standby.
func TestARecordOnThePrimaryServerIsRemoved(t *testing.T) {
	rs := fixedRecords("c")
	rs[0].Server = "a"
	if fixedTopology.fixedIn(rs[0]) {
		t.Error("taken for a fixed standby: its removal would bring it back")
	}
	if got := entryServers((&Leader{}).diff(fixedTopology, rs, 1).Remove); !slices.Equal(got, []string{"a"}) {
		t.Errorf("removes %v", got)
	}
}

// Also when another standby comes before it in the ring order: with the primary on "d", "a" is preferred to "b".
func TestAFixedStandbyGoesBeforeABetterPlacedOne(t *testing.T) {
	top := topology{ring: fixedTopology.ring, groups: []groupInfo{{ID: 1, Primary: "d", Port: 5432}}}
	w := (&Leader{}).diff(top, fixedRecords("a"), 1)
	if got := entryServers(w.Remove); !slices.Equal(got, []string{"a"}) || len(w.Add) != 0 {
		t.Errorf("removes %v adds %v", got, entryServers(w.Add))
	}
}
