// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
)

// A group whose primary is on a dead or suspect server is not asked for its figures (no connection, so no timeout for the whole page): the answer says why and the totals stay null
// (review of 0.4.1, M3). The store of this test has no connection settings: a group that was asked would panic.
func TestTotalsSkipTheGroupsOfSilentServers(t *testing.T) {
	cat := deadServerCatalog() // groups 1 and 2 have their primary on servers b and c
	for _, n := range cat.nodes {
		sv := cat.byNode[n.ID]
		found := false
		for _, x := range cat.servers {
			found = found || x == sv
		}
		if !found {
			cat.servers = append(cat.servers, sv)
		}
	}
	reg := ha.NewRegistry()
	reg.SetLiveness(fakeLiveness{"b": ha.PeerDead, "c": ha.PeerSuspect, "a": ha.PeerLive})
	s := &Store{opts: Options{HA: reg}}
	silent := s.silentServers(context.Background(), cat)
	if !silent["b"] || !silent["c"] || silent["a"] {
		t.Fatalf("silent servers %v", silent)
	}
	start := time.Now()
	got := s.askOtherGroups(context.Background(), &dbHandle{name: "d"}, cat, []int32{1, 2}, []string{`"public"."t"`})
	if len(got) != 2 || got[0].err == nil || got[1].err == nil || got[0].by != nil {
		t.Fatalf("answers %+v", got)
	}
	if time.Since(start) > time.Second {
		t.Errorf("the skipped groups took %v", time.Since(start))
	}
}

// The answers of the other groups of a page are reused for a few seconds, for the same groups and the same tables only.
func TestTotalsAreCachedForAFewSeconds(t *testing.T) {
	var c totalsCache
	now := time.Now()
	key := totalsKey("d", 0, []string{"a", "b"})
	ans := []groupAnswer{{by: map[string]groupSums{"a": {rows: 3}}}}
	if _, ok := c.get(key, []int32{1}, now); ok {
		t.Fatal("an empty cache answered")
	}
	c.put(key, []int32{1}, ans, now)
	if got, ok := c.get(key, []int32{1}, now.Add(totalsTTL-time.Second)); !ok || got[0].by["a"].rows != 3 {
		t.Fatalf("a fresh entry: %v %v", got, ok)
	}
	if _, ok := c.get(key, []int32{1}, now.Add(totalsTTL)); ok {
		t.Error("an expired entry was used")
	}
	if _, ok := c.get(key, []int32{1, 2}, now); ok {
		t.Error("an entry for other groups was used")
	}
	if _, ok := c.get(totalsKey("d", 0, []string{"a"}), []int32{1}, now); ok {
		t.Error("an entry for other tables was used")
	}
}
