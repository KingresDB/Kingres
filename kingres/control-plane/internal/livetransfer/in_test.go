// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"strings"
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
	if err != nil || p.SQL != `CREATE PUBLICATION "kingres_xfer_7" FOR TABLE "public"."t" WITH (publish = 'insert, update, delete', publish_via_partition_root = true)` {
		t.Errorf("%+v %v", p, err)
	}
	if _, err := CreateSourcePublication(7, nil, false); err == nil {
		t.Error("an empty publication")
	}
}

func TestDecideAppliesOnlyWhatIsNeither(t *testing.T) {
	cases := []struct {
		commit, copy, prog LSN
		want               Action
	}{
		{100, 100, 0, ActSkip}, // in the copy
		{99, 100, 0, ActSkip},
		{101, 100, 0, ActApply},
		{101, 100, 101, ActSkip}, // applied by a transaction that committed
		{102, 100, 101, ActApply},
		{50, 0, 50, ActSkip},
	}
	for _, c := range cases {
		if got := Decide(c.commit, c.copy, c.prog); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

func TestFence(t *testing.T) {
	if err := CheckFence(100, 3, 3, 101); err != nil {
		t.Error(err)
	}
	if err := CheckFence(100, 4, 3, 101); !errors.Is(err, ErrFenced) {
		t.Error("a newer leader's term did not fence")
	}
	if err := CheckFence(100, 3, 3, 100); !errors.Is(err, ErrFenced) {
		t.Error("an applied transaction was not fenced")
	}
	f := FenceFirst(9)
	if !strings.Contains(f.SQL, "FOR UPDATE") || f.Args[0] != int64(9) {
		t.Errorf("%+v", f)
	}
	l := FenceLast(9, 100, 120, 3)
	if !strings.Contains(l.SQL, "commit_lsn = $3 AND term = $4") || l.Args[0] != "0/78" || l.Args[2] != "0/64" {
		t.Errorf("%+v", l)
	}
}

func TestAckPosition(t *testing.T) {
	if AckPosition(100, 200, true) != 100 {
		t.Error("acknowledged what was only received")
	}
	if AckPosition(100, 200, false) != 200 {
		t.Error("an idle keepalive does not move")
	}
	if AckPosition(300, 200, false) != 300 {
		t.Error("went back")
	}
}

func TestBatchStatements(t *testing.T) {
	cols := []Col{{"id", "integer"}, {`na"me`, "character varying(20)"}}
	ins, err := InsertBatch("public", "t", cols)
	if err != nil || ins != `INSERT INTO "public"."t" ("id", "na""me") OVERRIDING SYSTEM VALUE SELECT u."id"::integer, u."na""me"::character varying(20) FROM unnest($1::text[], $2::text[]) AS u("id", "na""me")` {
		t.Errorf("%s %v", ins, err)
	}
	up, err := UpdateBatch("public", "t", []Col{{"v", "text"}}, []Col{{"id", "integer"}})
	if err != nil || up != `UPDATE "public"."t" AS t SET "v" = u."v"::text FROM unnest($1::text[], $2::text[]) AS u("v", "id") WHERE t."id" = u."id"::integer` {
		t.Errorf("%s %v", up, err)
	}
	del, err := DeleteBatch("public", "t", []Col{{"a", "integer"}, {"b", "text"}})
	if err != nil || del != `DELETE FROM "public"."t" AS t USING unnest($1::text[], $2::text[]) AS u("a", "b") WHERE t."a" = u."a"::integer AND t."b" = u."b"::text` {
		t.Errorf("%s %v", del, err)
	}
	if s, _ := TruncateStatement("public", "t"); s != `TRUNCATE "public"."t"` {
		t.Error(s)
	}
}

func TestBatchStatementsRefuseWhatIsNotAType(t *testing.T) {
	for _, ty := range []string{"", "integer; DROP TABLE x", "text -- c", `"My Type"`, "int)) --", "1abc"} {
		if _, err := InsertBatch("s", "t", []Col{{"a", ty}}); err == nil {
			t.Errorf("type %q accepted", ty)
		}
	}
	if _, err := InsertBatch("s", "t", nil); err == nil {
		t.Error("no columns")
	}
	if _, err := UpdateBatch("s", "t", nil, []Col{{"a", "int"}}); err == nil {
		t.Error("update without columns")
	}
	if _, err := DeleteBatch("s", "t", nil); err == nil {
		t.Error("delete without a key")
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
