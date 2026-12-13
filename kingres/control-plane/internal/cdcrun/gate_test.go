// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
)

type feed struct{ items []cce.Item }

func (f *feed) Hello() cce.Hello { return cce.Hello{} }
func (f *feed) Next(context.Context) (cce.Item, error) {
	if len(f.items) == 0 {
		return nil, io.EOF
	}
	it := f.items[0]
	f.items = f.items[1:]
	return it, nil
}
func (f *feed) Ack(context.Context, uint64) error { return nil }
func (f *feed) Close() error                      { return nil }

type fx struct {
	log      []string
	approved map[string]bool
	tables   map[string]cdcmirror.Table
}

func (f *fx) Get(n string) (cdcmirror.Table, bool)   { t, ok := f.tables[n]; return t, ok }
func (f *fx) Approved(n string, _ cce.Position) bool { return f.approved[n] }
func (f *fx) Block(_ context.Context, t, c string, _ cce.Position) error {
	f.log = append(f.log, "block "+t+" "+c)
	tb := f.tables[t]
	tb.State = cdcmirror.TableBlocked
	f.tables[t] = tb
	return nil
}
func (f *fx) CountSkipped(_ context.Context, t string, n int) error {
	f.log = append(f.log, fmt.Sprintf("skipped %s %d", t, n))
	return nil
}
func (f *fx) ConsumeApproval(_ context.Context, t string) error {
	f.log = append(f.log, "consume "+t)
	return nil
}
func (f *fx) Journal(_ context.Context, c, t string, _ any) error {
	f.log = append(f.log, "journal "+c+" "+t)
	return nil
}
func (f *fx) RestartSnapshot(_ context.Context, t string) error {
	f.log = append(f.log, "restart "+t)
	return nil
}

func run(t *testing.T, f *fx, set Settings, ev ...cce.Event) (*cce.Txn, error) {
	t.Helper()
	items := []cce.Item{
		&cce.Structure{ID: 1, Table: cce.TableName{Schema: "public", Name: "a"}},
		&cce.Structure{ID: 2, Table: cce.TableName{Schema: "public", Name: "b"}},
		&cce.Txn{ID: "x", Events: ev, Final: true, Position: cce.PostgresPosition(100)},
	}
	g := &Gate{In: &feed{items: items}, Settings: func() Settings { return set }, Tables: f, Effects: f}
	for i := 0; i < 3; i++ {
		it, err := g.Next(context.Background())
		if err != nil {
			return nil, err
		}
		if tx, ok := it.(*cce.Txn); ok {
			return tx, nil
		}
	}
	return nil, errors.New("no txn")
}

func newFx(states map[string]cdcmirror.TableState) *fx {
	f := &fx{approved: map[string]bool{}, tables: map[string]cdcmirror.Table{}}
	for n, s := range states {
		f.tables[n] = cdcmirror.Table{Name: n, State: s}
	}
	return f
}

var ins = func(id int) cce.Event { return cce.Event{Op: cce.OpInsert, StructureID: id} }
var trunc = func(id int) cce.Event { return cce.Event{Op: cce.OpTruncate, StructureID: id} }

func TestGateTruncateBlocksByDefaultAndPausesTheWholeMirror(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableMirrored, "public.b": cdcmirror.TableMirrored})
	_, err := run(t, f, Settings{OnBlocked: cdcmirror.BlockedPause}, ins(2), trunc(1))
	p, ok := IsPause(err)
	if !ok || p.Table != "public.a" || p.Code != "truncate_seen" {
		t.Fatalf("%v %v", err, f.log)
	}
	if len(f.log) != 1 || f.log[0] != "block public.a truncate_seen" {
		t.Fatalf("the table is blocked at the transaction and nothing else is written: %v", f.log)
	}
}

func TestGateTruncateApplySettingKeepsTheEventAndJournals(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableMirrored})
	tx, err := run(t, f, Settings{OnTruncate: cdcmirror.TruncApply, OnBlocked: cdcmirror.BlockedPause}, trunc(1), ins(1))
	if err != nil || len(tx.Events) != 2 || f.log[0] != "journal truncate_applied public.a" {
		t.Fatalf("%v %v %v", tx, err, f.log)
	}
}

func TestGateApprovedTruncateIsAppliedOnceAndConsumed(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableBlocked})
	f.approved["public.a"] = true
	tx, err := run(t, f, Settings{OnBlocked: cdcmirror.BlockedPause}, trunc(1))
	if err != nil || len(tx.Events) != 1 {
		t.Fatalf("%v %v", err, f.log)
	}
	if f.log[len(f.log)-1] != "consume public.a" {
		t.Fatalf("the approval is used up: %v", f.log)
	}
}

func TestGateBlockedTablePausesUnderPauseAndSkipsAndCountsUnderSkip(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableBlocked, "public.b": cdcmirror.TableMirrored})
	if _, err := run(t, f, Settings{OnBlocked: cdcmirror.BlockedPause}, ins(1)); err == nil {
		t.Fatal("an event of a blocked table must pause the mirror")
	} else if p, ok := IsPause(err); !ok || p.Code != "table_blocked" {
		t.Fatal(err)
	}
	f.log = nil
	tx, err := run(t, f, Settings{OnBlocked: cdcmirror.BlockedSkip}, ins(1), ins(2), ins(1))
	if err != nil || len(tx.Events) != 1 || tx.Events[0].StructureID != 2 {
		t.Fatalf("%+v %v", tx, err)
	}
	if len(f.log) != 1 || f.log[0] != "skipped public.a 2" {
		t.Fatalf("%v", f.log)
	}
}

func TestGateSkipModeBlocksTheTableThatMissedATruncate(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableMirrored})
	tx, err := run(t, f, Settings{OnBlocked: cdcmirror.BlockedSkip}, trunc(1), ins(1))
	if err != nil || len(tx.Events) != 0 {
		t.Fatalf("%+v %v", tx, err)
	}
	want := []string{"block public.a truncate_seen", "skipped public.a 2"}
	if fmt.Sprint(f.log) != fmt.Sprint(want) {
		t.Fatalf("%v", f.log)
	}
}

func TestGateTruncateOfASnapshottingTableRestartsItsSnapshot(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableSnapshotting})
	tx, err := run(t, f, Settings{OnBlocked: cdcmirror.BlockedPause}, trunc(1))
	if err != nil || len(tx.Events) != 1 || f.log[0] != "restart public.a" {
		t.Fatalf("%v %v", err, f.log)
	}
}

func TestGateDropsEventsOfExcludedTablesAndTablesOutsideTheMirror(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableExcluded})
	tx, err := run(t, f, Settings{OnBlocked: cdcmirror.BlockedPause}, ins(1), ins(2))
	if err != nil || len(tx.Events) != 0 || len(f.log) != 0 {
		t.Fatalf("%+v %v %v", tx, err, f.log)
	}
}

func TestAnomalyNamesTheTable(t *testing.T) {
	tb, code, ok := Anomaly(fmt.Errorf("group: %w", &applier.ErrRowMissing{Table: "public.a", Kind: 'u', Got: 0, Wants: 1}))
	if !ok || tb != "public.a" || code != "row_missing" {
		t.Fatal(tb, code, ok)
	}
	if _, c, ok := Anomaly(fmt.Errorf("%w: unexpected_duplicate: key", applier.ErrPlan)); !ok || c != "unexpected_duplicate" {
		t.Fatal(c, ok)
	}
	if _, _, ok := Anomaly(errors.New("connection reset")); ok {
		t.Fatal("an ordinary error is not an anomaly")
	}
}

// A table that was blocked at a transaction of a kind with GTIDs is approved again by the GTID of that transaction when it comes again after a resume: the synthetic order of
// such a stream is handed out again by the new session and may differ.
func TestApprovalOfAGtidKindMatchesTheGtidAndOthersTheOrder(t *testing.T) {
	s := &state{approvals: map[string]approval{
		"src.g": {order: []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 7}, gtid: "0-1-19"},
		"src.p": {order: []byte{0, 0, 0, 5}},
	}}
	if !s.Approved("src.g", cce.Position{Order: []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 9}, GTID: "0-1-19"}) {
		t.Error("the same GTID with another counter is the same transaction")
	}
	if s.Approved("src.g", cce.Position{Order: []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 7}, GTID: "0-1-20"}) {
		t.Error("another GTID is another transaction")
	}
	if !s.Approved("src.p", cce.Position{Order: []byte{0, 0, 0, 5}}) || s.Approved("src.p", cce.Position{Order: []byte{0, 0, 0, 6}}) {
		t.Error("without a GTID the order decides")
	}
	if s.Approved("src.none", cce.Position{Order: []byte{1}}) {
		t.Error("no approval, no match")
	}
}
