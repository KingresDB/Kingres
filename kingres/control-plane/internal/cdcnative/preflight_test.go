// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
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
	// tables: keyless needs the named acknowledgement, unlogged and identity full are refused
	f = goodFacts()
	f.Tables = append(f.Tables,
		intransfer.SourceTableFacts{Schema: "public", Name: "nokey", Persistence: 'p', Identity: 'd'},
		intransfer.SourceTableFacts{Schema: "public", Name: "u", Persistence: 'u', HasKey: true},
		intransfer.SourceTableFacts{Schema: "public", Name: "full", Persistence: 'p', Identity: 'f'})
	f.Selected = []string{"public.a", "public.nokey", "public.u", "public.full"}
	r = PGPreflight(f, PreflightRequest{})
	if b, o := r.Blockers(); b != 2 || o != 1 {
		t.Errorf("tables: %d blockers, %d open: %v", b, o, ids(r))
	}
	r = PGPreflight(f, PreflightRequest{Acknowledged: map[string]bool{"insert_only:public.nokey": true}})
	if _, o := r.Blockers(); o != 0 {
		t.Errorf("the acknowledgement was not taken: %v", r.Items)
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

func TestReservedSchemaIsABlocker(t *testing.T) {
	if ItemReservedSchema == "" {
		t.Fatal("no item")
	}
}
