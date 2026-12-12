// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

func TestLSNTextRoundTripAndPG19Padding(t *testing.T) {
	for _, c := range []struct {
		in   string
		want uint64
	}{{"0/0", 0}, {"0/20", 0x20}, {"0/00000020", 0x20}, {"1A/FF00", 0x1A0000FF00}, {"FFFFFFFF/FFFFFFFF", ^uint64(0)}} {
		got, err := parseLSN(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: %x %v", c.in, got, err)
		}
	}
	if lsnText(0x1A0000FF00) != "1A/FF00" {
		t.Error(lsnText(0x1A0000FF00))
	}
	if _, err := parseLSN("garbage"); err == nil {
		t.Error("garbage parsed")
	}
}

func TestFilterDropsCoveredAndKeepsOrder(t *testing.T) {
	p := Progress{Position: cce.PostgresPosition(100)}
	rest, n, err := Filter(p, []*cce.Txn{{ID: "a", Position: cce.PostgresPosition(90)}, {ID: "b", Position: cce.PostgresPosition(100)}, {ID: "c", Position: cce.PostgresPosition(101)}, {ID: "d", Position: cce.PostgresPosition(102)}})
	if err != nil || n != 2 || len(rest) != 2 || rest[0].ID != "c" || rest[1].ID != "d" {
		t.Fatalf("%v %d %v", rest, n, err)
	}
	// no position yet: nothing is covered
	rest, n, err = Filter(Progress{}, []*cce.Txn{{ID: "a"}})
	if err != nil || n != 0 || len(rest) != 1 {
		t.Fatalf("%v %d %v", rest, n, err)
	}
	// MySQL with GTID: the executed set decides (cce.GTIDContains), not the order
	gp := Progress{Position: cce.Position{Kind: cce.KindMySQL, GTID: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-5"}}
	rest, n, err = Filter(gp, []*cce.Txn{
		{ID: "a", Position: cce.Position{Kind: cce.KindMySQL, GTID: "3e11fa47-71ca-11e1-9e33-c80aa9429562:5"}},
		{ID: "b", Position: cce.Position{Kind: cce.KindMySQL, GTID: "3e11fa47-71ca-11e1-9e33-c80aa9429562:6"}}})
	if err != nil || n != 1 || len(rest) != 1 || rest[0].ID != "b" {
		t.Fatalf("a GTID set: %v %d %v", rest, n, err)
	}
}

func TestCheckFence(t *testing.T) {
	if err := CheckFence(Progress{Term: 3}, 3); err != nil {
		t.Error(err)
	}
	if err := CheckFence(Progress{Term: 2}, 3); err != nil {
		t.Error("an older row fenced the newer applier")
	}
	if err := CheckFence(Progress{Term: 4}, 3); !errors.Is(err, ErrFenced) {
		t.Errorf("a newer term did not fence: %v", err)
	}
}

func TestPGTransferStoreStatements(t *testing.T) {
	s := PGTransferStore{TransferID: 9}
	q, args := s.FenceFirst()
	if !strings.HasSuffix(q, "FOR UPDATE") || len(args) != 1 || args[0] != int64(9) {
		t.Errorf("%s %v", q, args)
	}
	p, err := s.Read(&fakeRow{lsn: "0/00000020", term: 3, seq: 5})
	if err != nil || p.Term != 3 || p.Seq != 5 {
		t.Fatalf("%+v %v", p, err)
	}
	if v, ok := cce.OrderLSN(p.Position.Order); !ok || v != 0x20 || p.Position.Kind != cce.KindPostgres {
		t.Errorf("%+v", p.Position)
	}
	if _, err := s.Read(&fakeRow{lsn: "zz", term: 1}); err == nil {
		t.Error("a bad lsn was read")
	}
	if _, err := s.Read(errRow{errors.New("boom")}); err == nil {
		t.Error("a scan error was lost")
	}
	next := s.Advance(p, cce.PostgresPosition(0x30))
	next.Term = 4
	if next.Seq != 6 || next.Term != 4 {
		t.Errorf("%+v", next)
	}
	q, args = s.FenceLast(p, next)
	// the guard is inside the statement: a failed guard makes the new position NULL
	if !strings.Contains(q, "CASE WHEN commit_lsn = $3::pg_lsn AND term = $4 AND commit_seq = $5 THEN $1::pg_lsn END") || !strings.Contains(q, "commit_seq = commit_seq + 1") {
		t.Error(q)
	}
	if len(args) != 5 || args[0] != "0/30" || args[1] != int64(9) || args[2] != "0/20" || args[3] != int64(4) || args[4] != int64(5) {
		t.Errorf("%v", args)
	}
}
