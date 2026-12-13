// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgnative

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
)

type fake struct {
	msgs  []pgoutput.Message
	ends  []pgoutput.LSN
	acked []pgoutput.LSN
}

func (f *fake) Next(ctx context.Context) (pgoutput.Message, pgoutput.LSN, error) {
	if len(f.msgs) == 0 {
		return nil, 0, io.EOF
	}
	m, e := f.msgs[0], f.ends[0]
	f.msgs, f.ends = f.msgs[1:], f.ends[1:]
	return m, e, nil
}
func (f *fake) Ack(ctx context.Context, l pgoutput.LSN) error {
	f.acked = append(f.acked, l)
	return nil
}
func (f *fake) Close() error { return nil }

func tup(vals ...string) pgoutput.Tuple {
	var t pgoutput.Tuple
	for _, v := range vals {
		switch v {
		case "NULL":
			t = append(t, pgoutput.Field{Kind: pgoutput.KindNull})
		case "?":
			t = append(t, pgoutput.Field{Kind: pgoutput.KindUnchanged})
		default:
			t = append(t, pgoutput.Field{Kind: pgoutput.KindText, Data: []byte(v)})
		}
	}
	return t
}

func TestTransactionsStructuresAndAck(t *testing.T) {
	rel := &pgoutput.Relation{ID: 7, Namespace: "public", Name: "t", Columns: []pgoutput.Column{{Key: true, Name: "id", TypeOID: 20}, {Name: "v", TypeOID: 25}}}
	f := &fake{msgs: []pgoutput.Message{
		pgoutput.Begin{XID: 5, Time: time.Unix(1, 0)}, rel, pgoutput.Insert{Relation: 7, New: tup("1", "a")},
		pgoutput.Update{Relation: 7, New: tup("1", "?")}, pgoutput.Update{Relation: 7, OldKind: 'K', Old: tup("1", "NULL"), New: tup("2", "b")},
		pgoutput.Delete{Relation: 7, OldKind: 'K', Old: tup("2", "NULL")}, pgoutput.Truncate{Relations: []uint32{7}},
		pgoutput.Commit{EndLSN: 0x100, Time: time.Unix(2, 0)},
		pgoutput.Begin{XID: 6}, pgoutput.Insert{Relation: 7, New: tup("3", "c")}, pgoutput.Commit{EndLSN: 0x200},
	}, ends: make([]pgoutput.LSN, 11)}
	s := New(f, cce.Hello{SourceID: "sys1"}, func(oid uint32, _ int32) string { return map[uint32]string{20: "bigint", 25: "text"}[oid] })
	ctx := context.Background()
	it, err := s.Next(ctx)
	st, ok := it.(*cce.Structure)
	if err != nil || !ok || st.Columns[0].KeyOrdinal != 1 || st.Columns[0].SourceType != "bigint" || st.Table.Name != "t" {
		t.Fatalf("structure first: %v %+v", err, it)
	}
	it, _ = s.Next(ctx)
	tx := it.(*cce.Txn)
	if tx.ID != "5" || tx.Seq != 1 || len(tx.Events) != 5 || tx.Position.Kind != cce.KindPostgres {
		t.Fatalf("txn %+v", tx)
	}
	if tx.Events[1].After[1].State != cce.Unavailable || tx.Events[2].Before[1].State != cce.Unavailable || tx.Events[2].Before[0].S != "1" || tx.Events[4].Op != cce.OpTruncate {
		t.Fatalf("events %+v", tx.Events)
	}
	if lsn, _ := cce.OrderLSN(tx.Position.Order); lsn != 0x100 {
		t.Fatalf("position %x", lsn)
	}
	it, _ = s.Next(ctx)
	if it.(*cce.Txn).Seq != 2 {
		t.Fatal("second txn")
	}
	if _, err := s.Next(ctx); err != io.EOF {
		t.Fatalf("end: %v", err)
	}
	if err := s.Ack(ctx, 1); err != nil || len(f.acked) != 1 || f.acked[0] != 0x100 {
		t.Fatalf("ack %v %v", f.acked, err)
	}
	if err := s.Ack(ctx, 2); err != nil || f.acked[1] != 0x200 {
		t.Fatalf("ack2 %v", f.acked)
	}
}

func TestStructureChangeIsAnnouncedAgain(t *testing.T) {
	r1 := &pgoutput.Relation{ID: 7, Name: "t", Columns: []pgoutput.Column{{Key: true, Name: "id"}}}
	r2 := &pgoutput.Relation{ID: 7, Name: "t", Columns: []pgoutput.Column{{Key: true, Name: "id"}, {Name: "new"}}}
	f := &fake{msgs: []pgoutput.Message{r1, r1, r2}, ends: make([]pgoutput.LSN, 3)}
	s := New(f, cce.Hello{}, nil)
	n := 0
	for {
		if _, err := s.Next(context.Background()); err != nil {
			break
		}
		n++
	}
	if n != 2 {
		t.Fatalf("structures announced: %d, wanted 2 (the same one is not repeated)", n)
	}
}

// An idle stream gets one heartbeat for a position and no more once it is acknowledged (a keepalive that moves nothing must not cost a cluster transaction a second).
func TestAcknowledgedPositionIsNotHeartbeatenAgain(t *testing.T) {
	f := &fake{msgs: []pgoutput.Message{nil, nil, nil}, ends: []pgoutput.LSN{100, 100, 100}}
	s := New(f, cce.Hello{}, nil)
	s.HeartbeatEvery = time.Nanosecond
	it, err := s.Next(context.Background())
	hb, ok := it.(*cce.Heartbeat)
	if err != nil || !ok {
		t.Fatalf("%T %v", it, err)
	}
	if err := s.Ack(context.Background(), hb.Seq); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	if it, err = s.Next(context.Background()); it != nil && err == nil {
		t.Errorf("a second heartbeat for an acknowledged position: %+v", it)
	}
}
