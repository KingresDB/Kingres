// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
)

func TestPreflightAsksForGeneratedColumnsThatAreNotCarried(t *testing.T) {
	facts := func(major int, stored, inKey bool) intransfer.SourceFacts {
		tb := intransfer.SourceTableFacts{Schema: "public", Name: "t", Persistence: 'p', Identity: 'd', HasKey: true, KeyColumns: []string{"id"},
			Columns: []intransfer.SourceColumn{{Name: "id"}, {Name: "g", Generated: true, Stored: stored}}}
		if inKey {
			tb.KeyColumns = []string{"id", "g"}
		}
		return intransfer.SourceFacts{Major: major, WALLevel: "logical", Replication: true, MaxSlots: 10, MaxSenders: 10, Tables: []intransfer.SourceTableFacts{tb}, Selected: []string{"public.t"}}
	}
	find := func(r Report, id string) (Item, bool) {
		for _, it := range r.Items {
			if it.ID == id {
				return it, true
			}
		}
		return Item{}, false
	}
	for _, c := range []struct {
		major         int
		stored, inKey bool
		asked, block  bool
	}{
		{15, true, false, true, false},
		{17, true, false, true, false},
		{17, true, true, true, true},
		{18, true, false, false, false},
		{19, true, true, false, false},
		{18, false, false, true, false},
		{19, false, false, true, false},
	} {
		r := PGPreflight(facts(c.major, c.stored, c.inKey), PreflightRequest{CanEmitMessage: true})
		it, asked := find(r, ItemGenerated)
		_, block := find(r, ItemGeneratedKey)
		if asked != c.asked || block != c.block {
			t.Errorf("%+v: %+v", c, r.Items)
		}
		if asked && (it.Severity != SevAcknowledge || AckCode(it.ID, it.Subject) != "generated_not_carried:public.t.g") {
			t.Errorf("%+v", it)
		}
	}
}

// A table without a key is mirrored insert-only; its generated columns are asked for all the same.
func TestPreflightAsksForGeneratedColumnsOfATableWithoutAKey(t *testing.T) {
	tb := intransfer.SourceTableFacts{Schema: "public", Name: "log", Persistence: 'p', Identity: 'd',
		Columns: []intransfer.SourceColumn{{Name: "v"}, {Name: "g", Generated: true, Stored: true}}}
	r := PGPreflight(intransfer.SourceFacts{Major: 17, WALLevel: "logical", Replication: true, MaxSlots: 10, MaxSenders: 10,
		Tables: []intransfer.SourceTableFacts{tb}, Selected: []string{"public.log"}}, PreflightRequest{CanEmitMessage: true})
	got := map[string]string{}
	for _, it := range r.Items {
		got[it.ID] = it.Subject
	}
	if got[ItemGenerated] != "public.log.g" || got[ItemInsertOnly] != "public.log" {
		t.Errorf("%+v", r.Items)
	}
}
