// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

func TestStreamOrdersRiseAboveSnapshotOrders(t *testing.T) {
	snap := SnapshotOrder(cce.KindMySQL, 1<<40)
	st := StreamOrder(cce.KindMySQL, 1)
	if bytes.Compare(st, snap) <= 0 {
		t.Fatal("a stream order must be above every snapshot order")
	}
	if bytes.Compare(StreamOrder(cce.KindMySQL, 2), st) <= 0 {
		t.Fatal("not rising")
	}
	if n, stream, ok := orderCounter(st); !ok || !stream || n != 1 {
		t.Fatalf("%d %v %v", n, stream, ok)
	}
	if n, stream, ok := orderCounter(snap); !ok || stream || n != 1<<40 {
		t.Fatalf("%d %v %v", n, stream, ok)
	}
	// a real MySQL order of a source without GTID (file number in the first four bytes) is not a counter
	if _, _, ok := orderCounter([]byte{0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 1, 0}); ok {
		t.Fatal("a binlog order is not a counter")
	}
}

func TestStampGivesGTIDPositionsAnOrder(t *testing.T) {
	s := &DbzSession{kind: cce.KindMariaDB, streamNext: 5}
	p := cce.Position{Kind: cce.KindMariaDB, GTID: "0-1-9"}
	s.stamp(&p)
	q := cce.Position{Kind: cce.KindMariaDB, GTID: "0-1-10"}
	s.stamp(&q)
	if bytes.Compare(q.Order, p.Order) <= 0 || !bytes.Equal(s.LastOrder(), q.Order) {
		t.Fatalf("%x %x", p.Order, q.Order)
	}
	// a position with an order of its own keeps it
	r := cce.Position{Kind: cce.KindMySQL, Order: []byte{0, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0, 9}}
	s.stamp(&r)
	if r.Order[3] != 3 {
		t.Fatal("changed a real order")
	}
}

func TestConvertsForwardAndBytesBetweenTheRunnerAndTheApplier(t *testing.T) {
	st := &cce.Structure{ID: 3, Table: cce.TableName{Schema: "s", Name: "t"}, Columns: []cce.Column{
		{Name: "id", SourceType: "INT", KeyOrdinal: 1},
		{Name: "blob", SourceType: "BLOB", Nullable: true},
		{Name: "d", SourceType: "DATETIME", Nullable: true, Length: 6},
		{Name: "tm", SourceType: "TIME", Nullable: true},
	}}
	s := &DbzSession{kind: cce.KindMySQL, conv: map[int]*tableConv{3: buildConv(cce.KindMySQL, st)}}
	tx := &cce.Txn{Events: []cce.Event{{StructureID: 3, Op: cce.OpInsert, After: cce.Row{cce.T("1"), cce.T("0aff"), cce.T("0000-00-00 00:00:00"), cce.T("26:30:00")}}}}
	if err := s.convertTxn(tx); err != nil {
		t.Fatal(err)
	}
	r := tx.Events[0].After
	if r[0].S != "1" || r[1].S != `\x0aff` {
		t.Fatalf("%+v", r)
	}
	if r[2].State != cce.Null {
		t.Fatalf("a zero date of a nullable column is NULL: %+v", r[2])
	}
	if r[3].S == "26:30:00" || r[3].State != cce.Text {
		t.Fatalf("a MySQL TIME becomes an interval: %+v", r[3])
	}
	// an unchanged value stays unavailable and a null stays null
	tx = &cce.Txn{Events: []cce.Event{{StructureID: 3, Op: cce.OpUpdate, Before: cce.Row{cce.T("1"), cce.U, cce.N, cce.N}, After: cce.Row{cce.T("1"), cce.U, cce.N, cce.N}}}}
	if err := s.convertTxn(tx); err != nil || tx.Events[0].After[1].State != cce.Unavailable || tx.Events[0].After[2].State != cce.Null {
		t.Fatalf("%+v %v", tx.Events[0].After, err)
	}
}

func TestARowThatDoesNotFitIsAMirrorProblemThatNamesTheCure(t *testing.T) {
	err := fmt.Errorf("run: %w", &cdcframe.Error{Code: "row_too_large", Message: "table src.docs, column body: the row is larger than 8388608 bytes"})
	code, detail, ok := RunnerProblem(err)
	if !ok || code != CodeRowTooLarge || !strings.Contains(detail, "src.docs") || !strings.Contains(detail, "body") || !strings.Contains(detail, "cdc.frameMaxBytes") {
		t.Fatalf("%v %q %q", ok, code, detail)
	}
	if _, _, ok := RunnerProblem(&cdcframe.Error{Code: "engine_failed"}); ok {
		t.Fatal("another code is a retry")
	}
	if _, _, ok := RunnerProblem(errors.New("x")); ok {
		t.Fatal("a plain error is a retry")
	}
}

func TestALifeSignOfTheRunnerIsABeatOfTheStream(t *testing.T) {
	s := &DbzSession{levels: map[string]chan levelAnswer{}}
	s.handle(&cdcframe.Alive{}) // no hook yet: nothing happens
	act := NewActivity(time.Now().Add(-time.Hour))
	s.SetAlive(act.Beat)
	if !act.View().LastBeat.IsZero() {
		t.Fatal("no beat before the life sign")
	}
	s.handle(&cdcframe.Alive{})
	if time.Since(act.View().LastBeat) > time.Minute || act.View().LastBeat.IsZero() {
		t.Fatalf("the life sign must beat the stream: %v", act.View().LastBeat)
	}
	if act.View().DataAbove([]byte{0}) {
		t.Fatal("a life sign is no data")
	}
}

// Review rev25mir H3: a table whose last snapshot row was read is not complete until the stream has a position, so a crash in between finds it still snapshotting and the
// start empties and copies it again (a table marked mirrored then would be strict while the connector reads every table once more).
func TestSnapshotTablesCompleteOnlyWhenTheStreamStarts(t *testing.T) {
	s := &DbzSession{kind: cce.KindOracle, copying: map[string]bool{"s.a": true, "s.b": true, "s.empty": true}, next: 1}
	done := map[string]cce.Position{}
	s.onComplete = func(tb string, at cce.Position) { done[tb] = at }
	chunk := func(table string, last bool) *cce.Txn {
		return &cce.Txn{Final: true, Events: []cce.Event{{Op: cce.OpRead, Snapshot: &cce.SnapshotRef{ID: table, Last: last}}}}
	}
	s.noteSnapshot(chunk("s.a", true))
	s.noteSnapshot(chunk("s.b", false))
	if len(done) != 0 {
		t.Fatalf("a table must not complete before the stream starts: %v", done)
	}
	at := cce.Position{Kind: cce.KindOracle, Order: []byte{0, 0, 0, 0, 0, 0, 0, 77}}
	s.streamStarted(at)
	if len(done) != 3 || string(done["s.a"].Order) != string(at.Order) || string(done["s.empty"].Order) != string(at.Order) {
		t.Fatalf("%v", done)
	}
	s.streamStarted(cce.Position{Kind: cce.KindOracle, Order: []byte{9}})
	if len(done) != 3 {
		t.Fatal("the end of the snapshot is reported once")
	}
}

type snapStore struct {
	Store
	began []string
}

func (s *snapStore) BeginTableSnapshot(_ context.Context, _ int64, schema, table, _ string) error {
	s.began = append(s.began, schema+"."+table)
	return nil
}

func TestEmptyTokenSendsMirroredTablesBackToTheSnapshot(t *testing.T) {
	st := &state{tables: map[string]*entry{
		"s.a": {rec: cdcstore.TableRecord{SourceSchema: "s", SourceTable: "a", State: "mirrored"}},
		"s.b": {rec: cdcstore.TableRecord{SourceSchema: "s", SourceTable: "b", State: "blocked"}},
		"s.c": {rec: cdcstore.TableRecord{SourceSchema: "s", SourceTable: "c", State: "snapshotting"}},
	}}
	open := func(context.Context, OpenArgs) (*Opened, error) { return nil, nil }
	fs := &snapStore{}
	r := &Runner{Store: fs, Open: open}
	if err := r.rereadFromEmptyToken(context.Background(), st, cce.Position{Token: []byte(`{"scn":1}`)}); err != nil || len(fs.began) != 0 {
		t.Fatalf("a start with a token goes on: %v %v", err, fs.began)
	}
	if err := r.rereadFromEmptyToken(context.Background(), st, cce.Position{}); err != nil {
		t.Fatal(err)
	}
	if len(fs.began) != 1 || fs.began[0] != "s.a" || st.tables["s.a"].rec.State != "snapshotting" || st.tables["s.b"].rec.State != "blocked" {
		t.Fatalf("%v %+v", fs.began, st.tables["s.a"])
	}
	fs.began = nil
	nat := &Runner{Store: fs} // the native reader resumes from its slot, never from a token
	st.tables["s.a"].rec.State = "mirrored"
	if err := nat.rereadFromEmptyToken(context.Background(), st, cce.Position{}); err != nil || len(fs.began) != 0 {
		t.Fatal("the native reader is not touched")
	}
}

// Review rev25mir M4: an Oracle SCN of a new database is small, and must still be above every snapshot order.
func TestSmallRealOrdersAreAboveSnapshotOrdersForThePositionalKinds(t *testing.T) {
	for _, k := range []cce.Kind{cce.KindOracle, cce.KindDB2, cce.KindSQLServer} {
		w := realOrderWidth(k)
		real := make([]byte, w)
		real[w-1] = 3 // the SCN 3
		snap := SnapshotOrder(k, 1<<40)
		if len(snap) != w+1 {
			t.Fatalf("%s: a snapshot order has the width of a marked order: %d", k, len(snap))
		}
		if bytes.Compare(MarkOrder(k, real), snap) <= 0 {
			t.Fatalf("%s: a real order below the snapshot counter would be dropped as covered", k)
		}
		s := &DbzSession{kind: k}
		p := cce.Position{Kind: k, Order: real}
		s.stamp(&p)
		if !bytes.Equal(p.Order, MarkOrder(k, real)) || !bytes.Equal(s.LastOrder(), p.Order) || len(MarkOrder(k, p.Order)) != w+1 {
			t.Fatalf("%s: %x", k, p.Order)
		}
	}
	if o := []byte{0, 0, 0, 5}; !bytes.Equal(MarkOrder(cce.KindMySQL, o), o) {
		t.Fatal("MySQL orders are not marked")
	}
}
