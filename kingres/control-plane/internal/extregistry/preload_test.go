// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"reflect"
	"strings"
	"testing"
)

var fixed = []string{"kingres_shard", "kingres_ledger", "kingres_columnar"}

func preloadRegistry(t *testing.T) *Registry {
	t.Helper()
	ver := []MajorVersions{{Major: 18, Versions: []string{"1"}, Default: "1"}}
	mk := func(name, lib string, rank int, status string) Entry {
		e := Entry{Name: name, Summary: name, Status: status, Classes: []string{"preload"}, Placement: PlacementPerNode, Preload: []string{lib}, PreloadRank: rank, NeedsPreload: true, Versions: ver}
		return e
	}
	x20 := mk("x20", "lib20", 30, StatusSupported)
	x20.NeedsPreload = false // a hook that may be loaded without its extension
	r, err := New(File{Revision: 1, Entries: []Entry{mk("x30", "lib30", 10, StatusSupported), mk("x10", "lib10", 20, StatusSupported), x20}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEffectiveOrdersByRankNotByInput(t *testing.T) {
	r := preloadRegistry(t)
	got, err := r.Effective(fixed, []string{"lib30", "lib10", "lib20"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "lib30", "lib10", "lib20"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("effective = %v, want %v", got, want)
	}
	// An empty extra list renders the fixed head alone: an existing installation is unchanged.
	if got, _ := r.Effective(fixed, nil); !reflect.DeepEqual(got, fixed) {
		t.Fatalf("empty extra: %v", got)
	}
	// Whatever the fixed head holds stays first and in its own order, also when the first release adds pg_stat_statements to it.
	head := append(append([]string{}, fixed...), "lib20")
	if got, _ := r.Effective(head, []string{"lib10"}); !reflect.DeepEqual(got, []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "lib20", "lib10"}) {
		t.Fatalf("a bigger head: %v", got)
	}
	// The caller's slices are not changed.
	in := []string{"lib30", "lib10"}
	_, _ = r.Effective(fixed, in)
	if in[0] != "lib30" {
		t.Fatal("Effective sorted its argument")
	}
}

func TestValidatePreload(t *testing.T) {
	r := preloadRegistry(t)
	cases := []struct {
		name  string
		extra []string
		want  string // "" for no problem
	}{
		{"fine", []string{"lib10", "lib20"}, ""},
		{"fixed", []string{"kingres_ledger"}, "fixed libraries"},
		{"duplicate", []string{"lib10", "lib10"}, "listed twice"},
		{"unknown", []string{"libzzz"}, "not a preload library"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := r.ValidatePreload(fixed, c.extra)
			if c.want == "" {
				if len(p) != 0 {
					t.Fatalf("problems: %v", p)
				}
				return
			}
			if len(p) != 1 || !strings.Contains(p[0].Message, c.want) {
				t.Fatalf("problems = %v, want one with %q", p, c.want)
			}
			if _, err := r.Effective(fixed, c.extra); err == nil {
				t.Fatal("Effective accepted a list that is refused")
			}
		})
	}
}

func TestPreloadDirection(t *testing.T) {
	cases := []struct {
		name     string
		old, new []string
		dir      string
		add, rem []string
		fails    bool
	}{
		{"same", []string{"a"}, []string{"a"}, DirectionNone, nil, nil, false},
		{"empty", nil, nil, DirectionNone, nil, nil, false},
		{"add", []string{"a"}, []string{"a", "b"}, DirectionAdd, []string{"b"}, nil, false},
		{"remove", []string{"a", "b"}, []string{"a"}, DirectionRemove, nil, []string{"b"}, false},
		{"reorder only", []string{"a", "b"}, []string{"b", "a"}, DirectionNone, nil, nil, false},
		{"both", []string{"a"}, []string{"b"}, DirectionNone, []string{"b"}, []string{"a"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, add, rem, err := PreloadDirection(c.old, c.new)
			if (err != nil) != c.fails || dir != c.dir || !reflect.DeepEqual(add, c.add) || !reflect.DeepEqual(rem, c.rem) {
				t.Fatalf("got %s %v %v %v", dir, add, rem, err)
			}
		})
	}
}

func insts() []Instance {
	return []Instance{
		{Server: "s2", ID: 3, Role: "primary", Group: 1, HasStandby: true},
		{Server: "s1", ID: 1, Role: "primary", Group: 0, HasStandby: true},
		{Server: "s3", ID: 2, Role: "standby", Group: 0},
		{Server: "s1", ID: 4, Role: "standby", Group: 1},
		{Server: "s3", ID: 5, Role: "primary", Group: 2}, // no standby: an outage
		{Server: "s2", ID: 6, Role: "standby", Group: 3},
		{Server: "s1", ID: 9, Role: "standby", Group: 1}, // the same server and group as 4: the id decides
	}
}

func idsOf(in []Instance) []int {
	var out []int
	for _, i := range in {
		out = append(out, i.ID)
	}
	return out
}

func TestRestartOrder(t *testing.T) {
	// Add: standbys first (groups ascending, the map group last), then primaries the same way.
	if got := idsOf(RestartOrder(DirectionAdd, insts())); !reflect.DeepEqual(got, []int{4, 9, 6, 2, 3, 5, 1}) {
		t.Errorf("add order = %v", got)
	}
	// Remove: primaries first, then standbys, the map group last in each phase.
	if got := idsOf(RestartOrder(DirectionRemove, insts())); !reflect.DeepEqual(got, []int{3, 5, 1, 4, 9, 6, 2}) {
		t.Errorf("remove order = %v", got)
	}
	if RestartOrder(DirectionNone, insts()) != nil || RestartOrder("", insts()) != nil {
		t.Error("no change means no restart")
	}
	if RestartOrder(DirectionAdd, nil) != nil && len(RestartOrder(DirectionAdd, nil)) != 0 {
		t.Error("no instances means no restart")
	}
	// The input is not reordered and the result does not depend on its order.
	in := insts()
	first := idsOf(RestartOrder(DirectionAdd, in))
	if in[0].ID != 3 {
		t.Error("RestartOrder changed its input")
	}
	rev := insts()
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	if !reflect.DeepEqual(first, idsOf(RestartOrder(DirectionAdd, rev))) {
		t.Error("the order depends on the order of the input")
	}
	// Within a group a standby never follows its primary on add, and always does on remove.
	pos := func(order []Instance, id int) int {
		for i, x := range order {
			if x.ID == id {
				return i
			}
		}
		return -1
	}
	add, rem := RestartOrder(DirectionAdd, insts()), RestartOrder(DirectionRemove, insts())
	if !(pos(add, 4) < pos(add, 3)) || !(pos(rem, 3) < pos(rem, 4)) {
		t.Error("standby before primary on add, primary before standby on remove")
	}
}

func TestOutage(t *testing.T) {
	if !(Instance{Role: "primary"}).Outage() || (Instance{Role: "primary", HasStandby: true}).Outage() || (Instance{Role: "standby"}).Outage() {
		t.Fatal("only a primary without a standby is an outage")
	}
}

func TestRemovalBlockers(t *testing.T) {
	r := preloadRegistry(t)
	got := r.RemovalBlockers([]string{"lib10", "lib20", "lib30"}, map[string][]string{"x10": {"db1", "db2"}, "x20": {"db3"}, "x30": nil})
	if len(got) != 1 || len(got["lib10"]) != 1 || got["lib10"][0] != "x10 (db1, db2)" {
		t.Fatalf("blockers = %v", got)
	}
	if got := r.NeedingLibrary("lib20"); len(got) != 0 {
		t.Fatalf("an entry that does not need its library loaded is not listed: %v", got)
	}
	if len(r.RemovalBlockers(nil, map[string][]string{"x10": {"db1"}})) != 0 {
		t.Fatal("nothing removed, nothing blocked")
	}
}
