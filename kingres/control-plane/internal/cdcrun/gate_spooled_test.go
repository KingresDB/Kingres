// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
)

// memSpool is a spooled transaction whose events are kept in a slice, so the test needs no file; it counts the opens and the largest number of events held at once by a reader.
type memSpool struct {
	evs      []cce.Event
	opens    int
	released bool
}

func (m *memSpool) Len() int { return len(m.evs) }
func (m *memSpool) Open() (cce.EventStream, error) {
	m.opens++
	return &memStream{evs: m.evs}, nil
}
func (m *memSpool) Release() error { m.released = true; return nil }

type memStream struct {
	evs []cce.Event
	i   int
}

func (s *memStream) Next() (cce.Event, error) {
	if s.i >= len(s.evs) {
		return cce.Event{}, io.EOF
	}
	s.i++
	return s.evs[s.i-1], nil
}
func (s *memStream) Close() error { return nil }

func runSpooled(t *testing.T, f *fx, set Settings, ev ...cce.Event) (*cce.Txn, *memSpool, error) {
	t.Helper()
	sp := &memSpool{evs: ev}
	items := []cce.Item{
		&cce.Structure{ID: 1, Table: cce.TableName{Schema: "public", Name: "a"}},
		&cce.Structure{ID: 2, Table: cce.TableName{Schema: "public", Name: "b"}},
		&cce.Txn{ID: "x", Spooled: sp, Final: true, Position: cce.PostgresPosition(100)},
	}
	g := &Gate{In: &feed{items: items}, Settings: func() Settings { return set }, Tables: f, Effects: f}
	for i := 0; i < 3; i++ {
		it, err := g.Next(context.Background())
		if err != nil {
			return nil, sp, err
		}
		if tx, ok := it.(*cce.Txn); ok {
			return tx, sp, nil
		}
	}
	return nil, sp, errors.New("no txn")
}

func eachOf(t *testing.T, tx *cce.Txn) []cce.Event {
	t.Helper()
	var out []cce.Event
	if err := tx.EachEvent(func(e *cce.Event) error { out = append(out, *e); return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

// Review rev25mir H1: a transaction that the client spooled to disk went round the gate, so a truncate in a large reload was applied under onTruncate=block.
func TestGateSpooledTruncateUnderBlockPausesTheMirror(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableMirrored, "public.b": cdcmirror.TableMirrored})
	_, sp, err := runSpooled(t, f, Settings{OnBlocked: cdcmirror.BlockedPause}, ins(2), trunc(1), ins(1))
	p, ok := IsPause(err)
	if !ok || p.Table != "public.a" || p.Code != "truncate_seen" {
		t.Fatalf("%v %v", err, f.log)
	}
	if len(f.log) != 1 || f.log[0] != "block public.a truncate_seen" || sp.released {
		t.Fatalf("%v", f.log)
	}
}

func TestGateSpooledDropsEventsOfBlockedAndExcludedTablesAndKeepsTheSpool(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableBlocked, "public.b": cdcmirror.TableMirrored})
	tx, sp, err := runSpooled(t, f, Settings{OnBlocked: cdcmirror.BlockedSkip}, ins(1), ins(2), ins(1), ins(2))
	if err != nil || tx.Spooled == nil || tx.Events != nil {
		t.Fatalf("%+v %v", tx, err)
	}
	if tx.EventCount() != 2 {
		t.Fatalf("count %d", tx.EventCount())
	}
	for _, e := range eachOf(t, tx) {
		if e.StructureID != 2 {
			t.Fatalf("an event of a blocked table got through: %+v", e)
		}
	}
	if len(f.log) != 1 || f.log[0] != "skipped public.a 2" {
		t.Fatalf("%v", f.log)
	}
	if err := tx.Spooled.Release(); err != nil || !sp.released {
		t.Fatal("the release reaches the file", err)
	}
	// every event kept: the transaction goes on as it is
	f2 := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableMirrored, "public.b": cdcmirror.TableMirrored})
	tx, sp, err = runSpooled(t, f2, Settings{OnBlocked: cdcmirror.BlockedPause}, ins(1), ins(2))
	if err != nil || tx.Spooled != sp || tx.EventCount() != 2 {
		t.Fatalf("%+v %v", tx, err)
	}
}

func TestGateSpooledApprovedTruncateIsAppliedAndConsumed(t *testing.T) {
	f := newFx(map[string]cdcmirror.TableState{"public.a": cdcmirror.TableBlocked})
	f.approved["public.a"] = true
	tx, _, err := runSpooled(t, f, Settings{OnBlocked: cdcmirror.BlockedPause}, trunc(1))
	if err != nil || tx.EventCount() != 1 || f.log[len(f.log)-1] != "consume public.a" {
		t.Fatalf("%v %v", err, f.log)
	}
}

// The activity record and the in-flight counter count the events of a spooled transaction: it is data for the cutover's proof, not a beat.
func TestActivityCountsASpooledTransactionAsData(t *testing.T) {
	sp := &memSpool{evs: []cce.Event{ins(1), ins(1)}}
	items := []cce.Item{&cce.Txn{ID: "x", Spooled: sp, Final: true, Position: cce.PostgresPosition(100)}}
	a := NewActivity(time.Now())
	fl := &Inflight{}
	s := &activitySource{Source: &feed{items: items}, A: a, F: fl}
	if _, err := s.Next(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !a.View().DataAbove(cce.PostgresPosition(1).Order) {
		t.Fatal("a spooled transaction above the level is data")
	}
	if fl.sum != 2 {
		t.Fatalf("in flight %d", fl.sum)
	}
}

func TestIsSnapshotReadsASpooledTransaction(t *testing.T) {
	rd := cce.Event{Op: cce.OpRead, StructureID: 1, Snapshot: &cce.SnapshotRef{ID: "s.t"}}
	if !isSnapshot(&cce.Txn{Spooled: &memSpool{evs: []cce.Event{rd, rd}}}) {
		t.Fatal("a spooled chunk of the snapshot is a snapshot transaction")
	}
	if isSnapshot(&cce.Txn{Spooled: &memSpool{evs: []cce.Event{rd, ins(1)}}}) {
		t.Fatal("a spooled transaction with a stream event is not")
	}
}
