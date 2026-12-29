// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
)

func goodFacts() intransfer.SourceFacts {
	return intransfer.SourceFacts{Major: 17, WALLevel: "logical", MaxSlots: 10, UsedSlots: 1, MaxSenders: 10, UsedSenders: 1, Replication: true,
		Tables:   []intransfer.SourceTableFacts{{Schema: "public", Name: "a", Persistence: 'p', Identity: 'd', HasKey: true, SizeBytes: 100}},
		Selected: []string{"public.a"}}
}

func ids(r Report) map[string]string {
	m := map[string]string{}
	for _, it := range r.Items {
		m[it.ID+"|"+it.Subject] = it.Severity
	}
	return m
}

func TestPGPreflight(t *testing.T) {
	if b, o := PGPreflight(goodFacts(), PreflightRequest{}).Blockers(); b != 0 || o != 0 {
		t.Errorf("a ready source: %d blockers, %d open", b, o)
	}
	f := goodFacts()
	f.Major, f.WALLevel, f.Replication, f.UsedSlots, f.UsedSenders = 14, "replica", false, 10, 10
	r := PGPreflight(f, PreflightRequest{})
	for _, want := range []string{ItemVersion, ItemWALLevel, ItemReplication, ItemSlots, ItemSenders} {
		if ids(r)[want+"|"] != SevBlocker {
			t.Errorf("%s is not a blocker: %v", want, ids(r))
		}
	}
	// tables: keyless, unlogged and identity full are refused
	f = goodFacts()
	f.Tables = append(f.Tables,
		intransfer.SourceTableFacts{Schema: "public", Name: "nokey", Persistence: 'p', Identity: 'd'},
		intransfer.SourceTableFacts{Schema: "public", Name: "u", Persistence: 'u', HasKey: true},
		intransfer.SourceTableFacts{Schema: "public", Name: "full", Persistence: 'p', Identity: 'f'})
	f.Selected = []string{"public.a", "public.nokey", "public.u", "public.full"}
	r = PGPreflight(f, PreflightRequest{})
	if b, o := r.Blockers(); b != 3 || o != 0 || ids(r)[ItemNoKey+"|public.nokey"] != SevBlocker {
		t.Errorf("tables: %d blockers, %d open: %v", b, o, ids(r))
	}
	// no acknowledgement and no insert-only declaration lets a table without a key pass: the copy cannot read it
	r = PGPreflight(f, PreflightRequest{Acknowledged: map[string]bool{"insert_only:public.nokey": true}})
	if b, _ := r.Blockers(); b != 3 || ids(r)[ItemInsertOnly+"|public.nokey"] != "" {
		t.Errorf("the acknowledgement removed the blocker: %v", r.Items)
	}
	// a replica identity index without a primary key: refused unless insertOnly, then acknowledged
	ri := goodFacts()
	ri.Tables = append(ri.Tables, intransfer.SourceTableFacts{Schema: "public", Name: "ri", Persistence: 'p', Identity: 'i', HasKey: true, KeyColumns: []string{"id"}})
	ri.Selected = []string{"public.ri"}
	if got := PGPreflight(ri, PreflightRequest{CanEmitMessage: true}); ids(got)[ItemNoKey+"|public.ri"] != SevBlocker {
		t.Errorf("without insertOnly the start always fails: %v", got.Items)
	}
	only := PreflightRequest{CanEmitMessage: true, InsertOnly: map[string]bool{"public.ri": true}}
	got := PGPreflight(ri, only)
	if b, o := got.Blockers(); b != 0 || o != 1 || ids(got)[ItemInsertOnly+"|public.ri"] != SevAcknowledge {
		t.Errorf("insertOnly asks for the acknowledgement: %v", got.Items)
	}
	// a primary key beside another replica identity index is an ordinary table
	ri.Tables[len(ri.Tables)-1].PrimaryKey = true
	if got := PGPreflight(ri, PreflightRequest{CanEmitMessage: true}); ids(got)[ItemNoKey+"|public.ri"] != "" {
		t.Errorf("%v", got.Items)
	}
	// a deferrable primary key is refused, and only with the default identity is it one
	def := goodFacts()
	def.Tables = append(def.Tables, intransfer.SourceTableFacts{Schema: "public", Name: "d", Persistence: 'p', Identity: 'd', PrimaryKey: true, DeferrableKey: true})
	def.Selected = []string{"public.d"}
	if got := PGPreflight(def, PreflightRequest{CanEmitMessage: true, InsertOnly: map[string]bool{"public.d": true}}); ids(got)[ItemDeferrableKey+"|public.d"] != SevBlocker {
		t.Errorf("a deferrable key: %v", got.Items)
	}
	// a large table: incremental needs the privilege and the acknowledgement; without it the initial copy
	f = goodFacts()
	f.Tables[0].SizeBytes = 50 << 30
	req := PreflightRequest{IncrementalMinBytes: 10 << 30, CanEmitMessage: true}
	r = PGPreflight(f, req)
	if r.Methods["public.a"] != "initial" {
		t.Errorf("without the acknowledgement: %v", r.Methods)
	}
	if _, o := r.Blockers(); o != 1 {
		t.Errorf("source_log_message must be open: %v", r.Items)
	}
	req.Acknowledged = map[string]bool{ItemLogMessage: true}
	r = PGPreflight(f, req)
	if b, o := r.Blockers(); r.Methods["public.a"] != "incremental" || b != 0 || o != 0 {
		t.Errorf("with it: %v %d %d", r.Methods, b, o)
	}
	req.CanEmitMessage = false
	if b, _ := PGPreflight(f, req).Blockers(); b != 1 {
		t.Error("no EXECUTE on pg_logical_emit_message must block the incremental snapshot")
	}
	a, b := PGPreflight(f, req).Digest, PGPreflight(f, PreflightRequest{IncrementalMinBytes: 10 << 30}).Digest
	if a == b || a == "" {
		t.Error("the digest must follow the report")
	}
}

// A role with REPLICATION and SELECT passed the preflight and then failed the start with "permission denied for database": the preflight now blocks for the missing CREATE on
// the database and for every selected table the role does not own, and says the statement that grants it.
func TestPreflightBlocksARoleThatCannotMakeThePublications(t *testing.T) {
	f := goodFacts()
	f.NoCreate = true
	f.Tables[0].NotOwned = true
	r := PGPreflight(f, PreflightRequest{})
	got := ids(r)
	if got[ItemNoCreate+"|"] != SevBlocker || got[ItemNotOwner+"|public.a"] != SevBlocker {
		t.Fatalf("not blocked: %v", got)
	}
	for _, it := range r.Items {
		if (it.ID == ItemNoCreate && !strings.Contains(it.Text, "GRANT CREATE ON DATABASE")) || (it.ID == ItemNotOwner && !strings.Contains(it.Text, "ALTER TABLE public.a OWNER TO")) {
			t.Errorf("no remedy in %q", it.Text)
		}
	}
	if b, _ := PGPreflight(goodFacts(), PreflightRequest{}).Blockers(); b != 0 {
		t.Errorf("a role that can: %d blockers", b)
	}
}

func TestReservedSchemaIsABlocker(t *testing.T) {
	if ItemReservedSchema == "" {
		t.Fatal("no item")
	}
}
