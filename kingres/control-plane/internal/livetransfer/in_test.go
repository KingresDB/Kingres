// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"testing"
)

func TestIncomingNamesAndCommands(t *testing.T) {
	if n, err := PrivateDatabaseName(testIdent); err != nil || n != "kingres_transfer_7_a1b2c3d4" {
		t.Errorf("%q %v", n, err)
	}
	if _, err := PrivateDatabaseName(Identity{}); err == nil {
		t.Error("an empty identity accepted")
	}
	if n, _ := CopySlotName(7, 3); n != "kingres_xfer_7_c3" {
		t.Error(n)
	}
	if _, err := CopySlotName(7, -1); err == nil {
		t.Error("negative copier")
	}
	c, _ := CreateMainSlotCommand(7)
	if c != `CREATE_REPLICATION_SLOT "kingres_xfer_7" LOGICAL pgoutput (SNAPSHOT 'nothing')` {
		t.Error(c)
	}
	c, _ = CreateCopySlotCommand(7, 0)
	if c != `CREATE_REPLICATION_SLOT "kingres_xfer_7_c0" TEMPORARY LOGICAL pgoutput (SNAPSHOT 'use')` {
		t.Error(c)
	}
	c, _ = StartReplicationCommand(7, 0x16B374D848)
	if c != `START_REPLICATION SLOT "kingres_xfer_7" LOGICAL 16/B374D848 (proto_version '1', publication_names 'kingres_xfer_7')` {
		t.Error(c)
	}
	p, err := CreateSourcePublication(7, []Table{{Schema: "public", Name: "t"}}, true)
	if err != nil || p.SQL != `CREATE PUBLICATION "kingres_xfer_7" FOR TABLE "public"."t" WITH (publish = 'insert, update, delete, truncate', publish_via_partition_root = true)` {
		t.Errorf("%+v %v", p, err)
	}
	if _, err := CreateSourcePublication(7, nil, false); err == nil {
		t.Error("an empty publication")
	}
}

func goodIn() InInput {
	return InInput{Major: 17, WALLevel: "logical", MaxSlots: 10, MaxSenders: 10, CopyWorkers: 4, Replication: true, CanLogin: true,
		Tables:   []SourceTable{{Schema: "public", Name: "a", HasKey: true, Persistence: 'p', SizeBytes: 100}},
		Selected: []string{"public.a"}, AllowedExt: []string{"pgcrypto"}, FreeBytes: 1 << 30}
}

func TestPreflightIn(t *testing.T) {
	if r := PreflightIn(goodIn(), nil); !r.CanStart || len(ids(r, Blocker)) != 0 {
		t.Fatalf("%+v", r.Items)
	}
	cases := map[string]struct {
		mut  func(*InInput)
		item string
	}{
		"version 14":   {func(i *InInput) { i.Major = 14 }, ItemSourceVersion},
		"version 20":   {func(i *InInput) { i.Major = 20 }, ItemSourceVersion},
		"wal level":    {func(i *InInput) { i.WALLevel = "replica" }, ItemSourceNotReady},
		"slots":        {func(i *InInput) { i.UsedSlots = 8 }, ItemSourceNotReady},
		"no replic":    {func(i *InInput) { i.Replication = false }, ItemSourceRole},
		"unlogged":     {func(i *InInput) { i.Tables[0].Persistence = 'u' }, ItemUnloggedTable},
		"keyless big":  {func(i *InInput) { i.Tables[0].HasKey = false; i.Tables[0].SizeBytes = 3 << 30 }, ItemTableTooBig},
		"extension":    {func(i *InInput) { i.Extensions = []string{"postgis"} }, ItemExtension},
		"large object": {func(i *InInput) { i.LargeObjects = 1 }, ItemLargeObjects},
		"space":        {func(i *InInput) { i.FreeBytes = 10 }, ItemSpace},
		"schema":       {func(i *InInput) { i.RefusedSchema = []string{"trigger"} }, ItemSchemaRefused},
		"row filter": {func(i *InInput) {
			i.Publication = &SourcePublication{Name: "p", Insert: true, Update: true, Delete: true, HasRowFilter: true}
		}, ItemForeignPub},
		"no delete": {func(i *InInput) { i.Publication = &SourcePublication{Name: "p", Insert: true, Update: true} }, ItemForeignPub},
	}
	for name, c := range cases {
		in := goodIn()
		c.mut(&in)
		r := PreflightIn(in, nil)
		if r.CanStart || ids(r, Blocker)[c.item] == 0 {
			t.Errorf("%s: %+v", name, r.Items)
		}
	}
	// a table of a table that is not selected is not looked at
	in := goodIn()
	in.Tables = append(in.Tables, SourceTable{Schema: "public", Name: "scratch", Persistence: 'u'})
	if r := PreflightIn(in, nil); !r.CanStart {
		t.Errorf("%+v", r.Items)
	}
}

func TestPreflightInKeylessTablesNeedTheirAcknowledgement(t *testing.T) {
	in := goodIn()
	in.Tables[0].HasKey = false
	r := PreflightIn(in, nil)
	if r.CanStart || ids(r, Acknowledge)[ItemTablesNoKey] != 1 {
		t.Fatalf("%+v", r.Items)
	}
	if r = PreflightIn(in, []string{"insert_only:public.a"}); !r.CanStart {
		t.Errorf("%+v", r.Items)
	}
	// the acknowledgement names the table: another table's does not do
	if r = PreflightIn(in, []string{"insert_only:public.b"}); r.CanStart {
		t.Error("an acknowledgement of another table was taken")
	}
}

type inSrc struct {
	log      *[]string
	failDrop bool
}

func (s *inSrc) Exec(_ context.Context, st Stmt) error {
	*s.log = append(*s.log, "src: "+st.SQL)
	return nil
}
func (s *inSrc) CreateMainSlot(_ context.Context, c string) (LSN, error) {
	*s.log = append(*s.log, "src: "+c)
	return 0x100, nil
}
func (s *inSrc) DropMainSlot(_ context.Context, st []Stmt) error {
	*s.log = append(*s.log, "src: drop slot")
	if s.failDrop {
		return errors.New("unreachable")
	}
	return nil
}

type inCl struct{ log *[]string }

func (c *inCl) CreateDatabase(_ context.Context, n string) error {
	*c.log = append(*c.log, "cluster: create "+n)
	return nil
}
func (c *inCl) DropDatabase(_ context.Context, n string) error {
	*c.log = append(*c.log, "cluster: drop "+n)
	return nil
}
func (c *inCl) Exists(context.Context, string) (bool, error) { return false, nil }

func newIn() (*InRun, *fakeJournal, *inSrc, *[]string) {
	log := &[]string{}
	j := &fakeJournal{log: log}
	s := &inSrc{log: log}
	return &InRun{Identity: testIdent, Tables: []Table{{Schema: "public", Name: "a"}}, Journal: j, Source: s, Cluster: &inCl{log: log}}, j, s, log
}

func TestInPrepareMakesTheSlotLast(t *testing.T) {
	r, j, _, log := newIn()
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.C0 != 0x100 {
		t.Errorf("C0 %v", r.C0)
	}
	order := []string{"cluster: create kingres_transfer_7_a1b2c3d4", "CREATE PUBLICATION", "CREATE_REPLICATION_SLOT"}
	last := -1
	for _, o := range order {
		i := index(*log, o)
		if i <= last {
			t.Fatalf("%q at %d after %d: %v", o, i, last, *log)
		}
		last = i
	}
	if j.states[len(j.states)-1] != StateCopying {
		t.Errorf("%v", j.states)
	}
	// a second run makes nothing again
	n := len(*log)
	if err := r.Prepare(context.Background()); err != nil || len(*log) != n {
		t.Errorf("made again: %v", (*log)[n:])
	}
}

func TestInPrepareTakesTheAdministratorsPublicationAndNeverDropsIt(t *testing.T) {
	r, _, _, log := newIn()
	r.OwnPublication = "their_pub"
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if index(*log, "CREATE PUBLICATION") >= 0 {
		t.Error("made a publication of its own")
	}
	if err := r.Teardown(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if index(*log, "DROP PUBLICATION") >= 0 {
		t.Error("dropped the administrator's publication")
	}
}

func TestInTeardownDropsTheSlotFirstAndStopsWhenItCannot(t *testing.T) {
	r, j, s, log := newIn()
	_ = r.Prepare(context.Background())
	*log = (*log)[:0]
	s.failDrop = true
	if err := r.Teardown(context.Background(), false); err == nil {
		t.Fatal("no error")
	}
	if index(*log, "DROP PUBLICATION") >= 0 || index(*log, "cluster: drop") >= 0 {
		t.Errorf("went on with the slot left: %v", *log)
	}
	s.failDrop = false
	*log = (*log)[:0]
	if err := r.Teardown(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if !(index(*log, "drop slot") < index(*log, "DROP PUBLICATION") && index(*log, "DROP PUBLICATION") < index(*log, "cluster: drop")) {
		t.Errorf("order: %v", *log)
	}
	if j.states[len(j.states)-1] != StateAbandoned {
		t.Errorf("%v", j.states)
	}
	// a finish keeps the database
	r, j, _, log = newIn()
	_ = r.Prepare(context.Background())
	if err := r.Teardown(context.Background(), true); err != nil || index(*log, "cluster: drop") >= 0 || j.states[len(j.states)-1] != StateFinished {
		t.Errorf("%v %v", err, *log)
	}
}

func TestPreflightInNeedsRightsToMakeThePublication(t *testing.T) {
	in := goodIn()
	in.NoCreate = true
	in.Tables[0].NotOwned = true
	rep := PreflightIn(in, nil)
	var found bool
	for _, it := range rep.Items {
		if it.ID == ItemSourceRole && it.Subject == "publication" && it.Severity == Blocker && it.Statement != "" {
			found = true
		}
	}
	if !found || rep.CanStart {
		t.Fatalf("%+v", rep)
	}
	// the administrator of the source made a publication: the rights are not needed
	in.Publication = &SourcePublication{Name: "p", Insert: true, Update: true, Delete: true, Truncate: true}
	if rep := PreflightIn(in, nil); !rep.CanStart {
		t.Fatalf("%+v", rep)
	}
	// a table that the role does not own but that is not selected does not matter
	in.Publication = nil
	in.NoCreate = false
	in.Tables = append(in.Tables, SourceTable{Schema: "public", Name: "other", HasKey: true, Persistence: 'p', NotOwned: true})
	in.Tables[0].NotOwned = false
	if rep := PreflightIn(in, nil); !rep.CanStart {
		t.Fatalf("%+v", rep)
	}
}

func TestPreflightInLedgerTablesNeedTheirAcknowledgement(t *testing.T) {
	in := goodIn()
	in.Ledger = map[string]string{"public.a": LedgerAppendOnly}
	r := PreflightIn(in, nil)
	if r.CanStart {
		t.Fatal("a ledger table started without its acknowledgement")
	}
	var found bool
	for _, it := range r.Items {
		if it.ID == ItemLedgerRestart && it.Severity == Acknowledge && !it.Given && it.Subject == "public.a" {
			found = true
		}
	}
	if !found {
		t.Fatalf("%+v", r.Items)
	}
	if r2 := PreflightIn(in, []string{ItemLedgerRestart}); !r2.CanStart {
		t.Fatalf("%+v", r2.Items)
	}
	// the digest depends on the marked tables, so a report read before the choice is stale
	if PreflightIn(goodIn(), nil).Digest == r.Digest {
		t.Error("the digest ignores the ledger tables")
	}
}

func TestPreflightInRefusesTheSchemasOfTheCluster(t *testing.T) {
	for _, s := range []string{"kingres", "kingres_transfer", "kingres_x"} {
		in := goodIn()
		in.Tables = []SourceTable{{Schema: s, Name: "a", HasKey: true, Persistence: 'p'}}
		in.Selected = []string{s + ".a"}
		if r := PreflightIn(in, nil); r.CanStart {
			t.Errorf("a table in the schema %s was accepted", s)
		}
	}
}

func TestPreflightInAPublicationWithoutTruncateNeedsItsAcknowledgement(t *testing.T) {
	in := goodIn()
	in.Publication = &SourcePublication{Name: "p", Insert: true, Update: true, Delete: true}
	r := PreflightIn(in, nil)
	if r.CanStart || ids(r, Acknowledge)[ItemTruncateNotPub] != 1 {
		t.Fatalf("a publication without truncate is an open acknowledgement: %+v", r.Items)
	}
	if r = PreflightIn(in, []string{ItemTruncateNotPub}); !r.CanStart {
		t.Errorf("the acknowledgement is not taken: %+v", r.Items)
	}
	in.Publication.Truncate = true
	if r = PreflightIn(in, nil); !r.CanStart || ids(r, Acknowledge)[ItemTruncateNotPub] != 0 {
		t.Errorf("a publication with truncate is not asked about: %+v", r.Items)
	}
}
