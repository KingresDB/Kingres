// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"errors"
	"io"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// chanSource is a cce.Source over a slice.
type chanSource struct {
	mu    sync.Mutex
	items []cce.Item
	acked uint64
}

func (s *chanSource) Hello() cce.Hello { return cce.Hello{Version: 1, Producer: "test"} }
func (s *chanSource) Next(ctx context.Context) (cce.Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) == 0 {
		return nil, io.EOF
	}
	it := s.items[0]
	s.items = s.items[1:]
	return it, nil
}
func (s *chanSource) Ack(ctx context.Context, up uint64) error {
	s.mu.Lock()
	s.acked = up
	s.mu.Unlock()
	return nil
}
func (s *chanSource) Close() error { return nil }

func fxTxn(lsn uint64, ev ...cce.Event) *cce.Txn {
	return &cce.Txn{ID: strconv.FormatUint(lsn, 10), Position: cce.PostgresPosition(lsn), Seq: lsn, Final: true, Events: ev}
}
func fxIns(id int, v string) cce.Event {
	return cce.Event{Op: cce.OpInsert, StructureID: 1, After: cce.Row{cce.T(strconv.Itoa(id)), cce.T(v)}}
}
func fxUpd(id int, v string) cce.Event {
	k := cce.T(strconv.Itoa(id))
	return cce.Event{Op: cce.OpUpdate, StructureID: 1, Before: cce.Row{k, cce.U}, After: cce.Row{k, cce.T(v)}}
}
func fxDel(id int) cce.Event {
	return cce.Event{Op: cce.OpDelete, StructureID: 1, Before: cce.Row{cce.T(strconv.Itoa(id)), cce.U}}
}

// TestApplierFenceAndLoop exercises the applier on a cluster: the progress row moves in the same cluster transaction as the changes, a replay is dropped, a newer
// term fences the applier, a progress row changed behind its back is noticed and read again, a statement that affects another number of rows aborts the whole group,
// and the loop applies a stream with a structure, a heartbeat and a transaction in fragments, and acknowledges what committed.
func TestApplierFenceAndLoop(t *testing.T) {
	c := clustertest.FormTLS(t, 1, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "afdb", "sharding": map[string]any{"enabled": true, "bucketCount": 6}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	ctx := context.Background()
	leader.Expect(201, "POST", "/roles", map[string]any{"name": "afuser", "password": "AF-Passw0rd-user-1", "clusterRoles": []string{"kingres_ops"}})
	svc := leader.ServicePG("afdb")
	for _, s := range []string{
		"SET kingres_shard.enable_routing = off",
		"create table public.aft (id bigint primary key, v text)",
		"create schema kingres_transfer",
		"create table kingres_transfer.progress (transfer_id bigint primary key, commit_lsn pg_lsn not null, term bigint not null, commit_seq bigint not null default 0)",
		"insert into kingres_transfer.progress values (7, '0/0', 1, 0)",
		"GRANT USAGE ON SCHEMA public TO afuser",
		"GRANT SELECT, INSERT, UPDATE, DELETE ON public.aft TO afuser",
	} {
		if _, err := svc.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	tbl := func(path applier.Path) map[int]*applier.Table {
		return map[int]*applier.Table{1: {Schema: "public", Name: "aft", Types: []string{"bigint", "text"}, Path: path,
			Structure: &cce.Structure{ID: 1, Table: cce.TableName{Schema: "public", Name: "aft"}, Columns: []cce.Column{{Name: "id", KeyOrdinal: 1}, {Name: "v"}}}}}
	}
	newApplier := func(term int64, path applier.Path) *applier.Applier {
		return &applier.Applier{Planner: &applier.Planner{Tables: tbl(path)}, Store: applier.PGTransferStore{TransferID: 7}, Role: "afuser", Term: term}
	}
	rows := func() string {
		var s string
		if err := svc.QueryRow(ctx, "select coalesce(string_agg(id||'='||v, ',' order by id), '') from public.aft").Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	progress := func() (int64, int64, int64) {
		var l int64
		var term, seq int64
		if err := svc.QueryRow(ctx, "select (commit_lsn - '0/0')::bigint, term, commit_seq from kingres_transfer.progress where transfer_id = 7").Scan(&l, &term, &seq); err != nil {
			t.Fatal(err)
		}
		return l, term, seq
	}
	want := func(what, got, exp string) {
		t.Helper()
		if got != exp {
			t.Fatalf("%s: got %q, wanted %q", what, got, exp)
		}
	}

	// 1. a group commits with its progress
	a := newApplier(1, applier.PathNet)
	res, err := a.ApplyGroup(ctx, svc, []*cce.Txn{fxTxn(0x10, fxIns(1, "a"), fxIns(2, "b")), fxTxn(0x20, fxUpd(1, "a2"), fxDel(2), fxIns(3, "c"))})
	if err != nil || res.Applied != 2 {
		t.Fatalf("first group: %+v %v", res, err)
	}
	want("rows", rows(), "1=a2,3=c")
	if l, term, seq := progress(); l != 0x20 || term != 1 || seq != 1 {
		t.Fatalf("progress after the first group: %x %d %d", l, term, seq)
	}
	// 2. a replay of the same transactions (a crash after the commit) is dropped, the one new transaction is applied
	a = newApplier(1, applier.PathNet)
	res, err = a.ApplyGroup(ctx, svc, []*cce.Txn{fxTxn(0x10, fxIns(1, "a"), fxIns(2, "b")), fxTxn(0x20, fxUpd(1, "a2"), fxDel(2), fxIns(3, "c")), fxTxn(0x30, fxIns(4, "d"))})
	if err != nil || res.Applied != 1 || res.Skipped != 2 {
		t.Fatalf("replay: %+v %v", res, err)
	}
	want("rows after the replay", rows(), "1=a2,3=c,4=d")
	// 3. a progress row changed behind the applier's back is noticed (it holds Known from its last group); the group is not applied
	if _, err := svc.Exec(ctx, "update kingres_transfer.progress set commit_seq = commit_seq + 5 where transfer_id = 7"); err != nil {
		t.Fatal(err)
	}
	_, err = a.ApplyGroup(ctx, svc, []*cce.Txn{fxTxn(0x40, fxIns(5, "e"))})
	if !errors.Is(err, applier.ErrStale) {
		t.Fatalf("a changed progress row: %v", err)
	}
	want("rows after the stale group", rows(), "1=a2,3=c,4=d")
	if res, err = a.ApplyGroup(ctx, svc, []*cce.Txn{fxTxn(0x40, fxIns(5, "e"))}); err != nil || res.Applied != 1 {
		t.Fatalf("after the stale one is read again: %+v %v", res, err)
	}
	// 4. a newer term fences the applier
	if _, err := svc.Exec(ctx, "update kingres_transfer.progress set term = 2 where transfer_id = 7"); err != nil {
		t.Fatal(err)
	}
	_, err = newApplier(1, applier.PathNet).ApplyGroup(ctx, svc, []*cce.Txn{fxTxn(0x50, fxIns(6, "f"))})
	if !errors.Is(err, applier.ErrFenced) {
		t.Fatalf("a newer term: %v", err)
	}
	want("rows after the fenced group", rows(), "1=a2,3=c,4=d,5=e")
	// 5. a statement that affects another number of rows aborts the whole group: the earlier statements of the group and the progress are rolled back
	b := newApplier(2, applier.PathRowwise)
	l0, _, s0 := progress()
	_, err = b.ApplyGroup(ctx, svc, []*cce.Txn{fxTxn(0x60, fxIns(7, "g")), fxTxn(0x70, fxUpd(99, "nope"))})
	var miss *applier.ErrRowMissing
	if !errors.As(err, &miss) {
		t.Fatalf("a missing row: %v", err)
	}
	want("rows after the aborted group", rows(), "1=a2,3=c,4=d,5=e")
	if l, _, s := progress(); l != l0 || s != s0 {
		t.Fatalf("progress moved by the aborted group: %x %d", l, s)
	}
	// the connection is usable after the abort
	if res, err = b.ApplyGroup(ctx, svc, []*cce.Txn{fxTxn(0x60, fxIns(7, "g"))}); err != nil || res.Applied != 1 {
		t.Fatalf("after the abort: %+v %v", res, err)
	}

	// 6. the loop: a structure, transactions, a heartbeat, a transaction in two fragments; the acknowledgement is the last sequence
	st := &cce.Structure{ID: 1, Table: cce.TableName{Schema: "public", Name: "aft"}, Columns: []cce.Column{{Name: "id", KeyOrdinal: 1}, {Name: "v"}}}
	frag1 := fxTxn(0x90, fxIns(10, "x"))
	frag1.Final = false
	frag2 := fxTxn(0x90, fxIns(11, "y"))
	frag2.Fragment, frag2.Seq = 1, 0x90
	src := &chanSource{items: []cce.Item{st, fxTxn(0x80, fxIns(9, "i")), frag1, frag2, &cce.Heartbeat{Position: cce.PostgresPosition(0xA0), Seq: 0xA0}}}
	lp := &applier.Loop{A: newApplier(2, applier.PathNet), Conn: svc, Src: src,
		OnStructure: func(s *cce.Structure) (*applier.Table, error) {
			return &applier.Table{Schema: "public", Name: "aft", Types: []string{"bigint", "text"}, Path: applier.PathNet, Structure: s}, nil
		}}
	lp.A.Planner.Tables = map[int]*applier.Table{}
	if err := lp.Run(ctx); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("loop: %v", err)
	}
	want("rows after the loop", rows(), "1=a2,3=c,4=d,5=e,7=g,9=i,10=x,11=y")
	if l, _, _ := progress(); l != 0xA0 {
		t.Fatalf("progress after the heartbeat: %x", l)
	}
	if src.acked != 0xA0 {
		t.Fatalf("acknowledged %x", src.acked)
	}
}
