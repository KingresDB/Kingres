// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

func TestApplyGroupCommitsOnceWithTheFence(t *testing.T) {
	f := newFake(100, 3)
	a := newApplier(f)
	res, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(110, 1, 1), lsnTxn(120, 2, 2)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 2 || res.Statements != 1 || f.commits != 1 || f.lsn != 120 || f.seq != 1 || a.Known == nil || a.Known.Seq != 1 {
		t.Fatalf("%+v commits %d lsn %d seq %d", res, f.commits, f.lsn, f.seq)
	}
	b := f.batches[len(f.batches)-1]
	if b[0] != "BEGIN" || b[7] != "SET LOCAL ROLE \"alice\"" && b[7] != "SET LOCAL ROLE alice" || b[len(b)-2] != "RESET ROLE" {
		t.Errorf("%v", b)
	}
	// the second group needs no read of the row: one batch
	n := len(f.batches)
	if _, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(130, 3, 3)}); err != nil || len(f.batches) != n+1 {
		t.Fatalf("%v %d", err, len(f.batches)-n)
	}
}

func TestApplyGroupDropsAReplayAndWritesNothing(t *testing.T) {
	f := newFake(100, 3)
	a := newApplier(f)
	res, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(90, 1, 1), lsnTxn(100, 2, 2)})
	if err != nil || res.Skipped != 2 || res.Applied != 0 || f.commits != 0 {
		t.Fatalf("%+v %v commits %d", res, err, f.commits)
	}
	// half replayed: only the new one is applied
	res, err = a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(100, 2, 2), lsnTxn(105, 3, 3)})
	if err != nil || res.Skipped != 1 || res.Applied != 1 || f.lsn != 105 {
		t.Fatalf("%+v %v lsn %d", res, err, f.lsn)
	}
}

func TestApplyGroupRowMissingRollsBackTheWholeGroup(t *testing.T) {
	f := newFake(100, 3)
	f.affect = func(string, []any) int64 { return 0 }
	a := newApplier(f)
	_, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(110, 1, 1), lsnTxn(120, 2, 2)})
	var rm *ErrRowMissing
	if !errors.As(err, &rm) || rm.Got != 0 || rm.Wants != 2 {
		t.Fatalf("%v", err)
	}
	if f.commits != 0 || f.rollbacks != 1 || f.lsn != 100 || a.Known != nil || Retryable(err) {
		t.Errorf("commits %d rollbacks %d lsn %d", f.commits, f.rollbacks, f.lsn)
	}
}

func TestApplyGroupFencedByANewerTerm(t *testing.T) {
	f := newFake(100, 5)
	a := newApplier(f)
	a.Term = 4
	if _, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(110, 1, 1)}); !errors.Is(err, ErrFenced) || f.commits != 0 {
		t.Fatalf("%v", err)
	}
	// the row moves to a newer term between two groups: the guard raises on the server, and the applier says fenced
	f = newFake(100, 4)
	a = newApplier(f)
	if _, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(110, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	f.term = 6
	_, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(120, 2, 2)})
	if !errors.Is(err, ErrFenced) || f.commits != 1 || a.Known != nil {
		t.Fatalf("%v commits %d", err, f.commits)
	}
}

func TestApplyGroupStaleRowIsDetectedAndReread(t *testing.T) {
	f := newFake(100, 3)
	a := newApplier(f)
	if _, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(110, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	// another applier of the same term moved the row: the fence read sees it
	f.lsn, f.seq = 500, 9
	_, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(120, 2, 2)})
	if !errors.Is(err, ErrStale) || a.Known != nil || f.commits != 1 {
		t.Fatalf("%v commits %d", err, f.commits)
	}
	// the next call reads the row again and drops what it covers
	res, err := a.ApplyGroup(context.Background(), f, []*cce.Txn{lsnTxn(120, 2, 2)})
	if err != nil || res.Skipped != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRetryableClassification(t *testing.T) {
	for _, c := range []string{"KS001", "40001", "40P01", "57P01", "55P03", "08006", "08001"} {
		if !Retryable(&pgconn.PgError{Code: c}) {
			t.Errorf("%s not retryable", c)
		}
	}
	for _, c := range []string{"23505", "42P01", "23502", "0A000"} {
		if Retryable(&pgconn.PgError{Code: c}) {
			t.Errorf("%s retryable", c)
		}
	}
	if Retryable(errors.New("plain")) || Retryable(&ErrRowMissing{}) {
		t.Error("a plain error is retryable")
	}
}

func newLoop(f *fakeConn, src *fakeSource) *Loop {
	return &Loop{A: newApplier(f), Conn: f, Src: src, MaxWait: 20 * time.Millisecond}
}

func TestLoopGroupsAcksTheMaxSeqAndEndsOnEOF(t *testing.T) {
	f := newFake(100, 3)
	src := &fakeSource{items: []cce.Item{lsnTxn(110, 1, 1), lsnTxn(120, 2, 2), lsnTxn(130, 3, 3)}}
	var groups []Result
	l := newLoop(f, src)
	l.OnGroup = func(r Result) { groups = append(groups, r) }
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	applied := 0
	for _, g := range groups {
		applied += g.Applied
	}
	if applied != 3 || f.lsn != 130 || len(src.acks) == 0 || src.acks[len(src.acks)-1] != 3 {
		t.Fatalf("groups %v lsn %d acks %v", groups, f.lsn, src.acks)
	}
}

func TestLoopMaxTxnsBoundsAGroup(t *testing.T) {
	f := newFake(0, 1)
	var items []cce.Item
	for i := 1; i <= 7; i++ {
		items = append(items, lsnTxn(uint64(10*i), uint64(i), int64(i)))
	}
	src := &fakeSource{items: items}
	l := newLoop(f, src)
	l.MaxTxns = 3
	l.MaxWait = time.Second
	var sizes []int
	l.OnGroup = func(r Result) { sizes = append(sizes, r.Applied) }
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, s := range sizes {
		if s > 3 {
			t.Errorf("a group of %d", s)
		}
		total += s
	}
	if total != 7 || f.lsn != 70 {
		t.Fatalf("%v lsn %d", sizes, f.lsn)
	}
}

func TestLoopStructureIsABarrierAndRegistersTheTable(t *testing.T) {
	f := newFake(0, 1)
	st := &cce.Structure{ID: 1, Table: cce.TableName{Schema: "public", Name: "t"}}
	src := &fakeSource{items: []cce.Item{st, lsnTxn(10, 1, 1), lsnTxn(20, 2, 2), st, lsnTxn(30, 3, 3)}}
	a := &Applier{Planner: &Planner{}, Store: PGTransferStore{TransferID: 7}, Role: "alice", Term: 1}
	seen := 0
	l := &Loop{A: a, Conn: f, Src: src, MaxWait: 20 * time.Millisecond, OnStructure: func(s *cce.Structure) (*Table, error) { seen++; return tbl(PathNet), nil }}
	var sizes []int
	l.OnGroup = func(r Result) { sizes = append(sizes, r.Applied) }
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	// the second structure ends the group before it: [1 2] then [3] at the latest
	if seen != 2 || f.lsn != 30 || len(sizes) < 2 || sizes[len(sizes)-1] != 1 {
		t.Fatalf("seen %d sizes %v lsn %d", seen, sizes, f.lsn)
	}
	// a structure error stops the loop, after the group before it was applied
	f = newFake(0, 1)
	src = &fakeSource{items: []cce.Item{lsnTxn(10, 1, 1), st}}
	l = &Loop{A: newApplier(f), Conn: f, Src: src, OnStructure: func(*cce.Structure) (*Table, error) { return nil, errors.New("structure_changed") }}
	if err := l.Run(context.Background()); err == nil || err.Error() != "structure_changed" || f.lsn != 10 {
		t.Fatalf("%v lsn %d", err, f.lsn)
	}
}

func TestLoopMergesFragmentsIntoOneTransaction(t *testing.T) {
	f := newFake(0, 1)
	mk := func(id int64, final bool, frag int) *cce.Txn {
		x := lsnTxn(50, 1, id)
		x.Final, x.Fragment = final, frag
		return x
	}
	src := &fakeSource{items: []cce.Item{mk(1, false, 0), mk(2, false, 1), mk(3, true, 2)}}
	var res []Result
	l := newLoop(f, src)
	l.OnGroup = func(r Result) { res = append(res, r) }
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Applied != 1 || res[0].Statements != 1 || f.lsn != 50 {
		t.Fatalf("%+v lsn %d", res, f.lsn)
	}
	// a stream that ends inside a transaction never applies the fragments
	f = newFake(0, 1)
	src = &fakeSource{items: []cce.Item{mk(1, false, 0)}}
	if err := newLoop(f, src).Run(context.Background()); err != nil || f.commits != 0 {
		t.Fatalf("%v commits %d", err, f.commits)
	}
}

func TestLoopHeartbeatAdvancesTheRowAndIsAcked(t *testing.T) {
	f := newFake(100, 1)
	src := &fakeSource{items: []cce.Item{&cce.Heartbeat{Position: cce.PostgresPosition(400), Seq: 4}}}
	if err := newLoop(f, src).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.lsn != 400 || f.seq != 1 || len(src.acks) != 1 || src.acks[0] != 4 {
		t.Fatalf("lsn %d seq %d acks %v", f.lsn, f.seq, src.acks)
	}
}

func TestLoopRetriesARetryableErrorThenSucceeds(t *testing.T) {
	f := newFake(100, 1)
	f.failBatch = []error{&pgconn.PgError{Code: "KS001"}, &pgconn.PgError{Code: "40001"}}
	src := &fakeSource{items: []cce.Item{lsnTxn(110, 1, 1)}}
	if err := newLoop(f, src).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.lsn != 110 || f.rollbacks != 2 || f.commits != 1 || len(src.acks) != 1 {
		t.Fatalf("lsn %d rollbacks %d commits %d acks %v", f.lsn, f.rollbacks, f.commits, src.acks)
	}
}

func TestLoopGivesUpAfterTheRetriesAndDoesNotAck(t *testing.T) {
	f := newFake(100, 1)
	for i := 0; i < 10; i++ {
		f.failBatch = append(f.failBatch, &pgconn.PgError{Code: "KS001"})
	}
	src := &fakeSource{items: []cce.Item{lsnTxn(110, 1, 1)}}
	l := newLoop(f, src)
	l.Retries = 1
	err := l.Run(context.Background())
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "KS001" || len(src.acks) != 0 || f.lsn != 100 {
		t.Fatalf("%v acks %v", err, src.acks)
	}
}

func TestLoopRowMissingEndsTheLoopAndAcksNothing(t *testing.T) {
	f := newFake(100, 1)
	f.affect = func(string, []any) int64 { return 0 }
	src := &fakeSource{items: []cce.Item{lsnTxn(110, 1, 1), lsnTxn(120, 2, 2)}}
	err := newLoop(f, src).Run(context.Background())
	var rm *ErrRowMissing
	if !errors.As(err, &rm) || len(src.acks) != 0 || f.lsn != 100 || f.commits != 0 || len(f.batches) != 2 && len(f.batches) != 1 {
		t.Fatalf("%v acks %v batches %d", err, src.acks, len(f.batches))
	}
}

func TestLoopFencedEndsWithErrFenced(t *testing.T) {
	f := newFake(100, 9)
	src := &fakeSource{items: []cce.Item{lsnTxn(110, 1, 1)}}
	l := newLoop(f, src)
	l.A.Term = 1
	if err := l.Run(context.Background()); !errors.Is(err, ErrFenced) || len(src.acks) != 0 {
		t.Fatalf("%v", err)
	}
}

func TestLoopStaleRowIsReadAgainAndTheReplayIsDropped(t *testing.T) {
	f := newFake(100, 1)
	l := newLoop(f, &fakeSource{items: []cce.Item{lsnTxn(110, 1, 1)}})
	// the applier remembers an older row; the real row is further on and covers the transaction
	l.A.Known = &Progress{Position: cce.PostgresPosition(50), Term: 1}
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.commits != 1 || f.lsn != 110 {
		t.Fatalf("commits %d lsn %d", f.commits, f.lsn)
	}
}

func TestLoopSourceErrorFlushesTheGroupThenReturnsIt(t *testing.T) {
	f := newFake(100, 1)
	boom := errors.New("the stream broke")
	src := &fakeSource{items: []cce.Item{lsnTxn(110, 1, 1)}, err: boom}
	if err := newLoop(f, src).Run(context.Background()); !errors.Is(err, boom) || f.lsn != 110 {
		t.Fatalf("%v lsn %d", err, f.lsn)
	}
}

func TestLoopContextCancelEndsCleanly(t *testing.T) {
	f := newFake(100, 1)
	src := &fakeSource{items: []cce.Item{lsnTxn(110, 1, 1)}, block: true}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- newLoop(f, src).Run(ctx) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) && err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not end")
	}
	if f.lsn != 110 {
		t.Errorf("the queued transaction was lost: %d", f.lsn)
	}
}

// A structure may arrive between the fragments of one transaction (a table the transaction touches later): the table is registered at once and the transaction is still
// applied as one group at its last fragment.
func TestLoopStructureBetweenFragmentsRegistersAndKeepsTheTransaction(t *testing.T) {
	f := newFake(0, 1)
	mk := func(id int64, final bool, frag int) *cce.Txn {
		x := lsnTxn(50, 1, id)
		x.Final, x.Fragment = final, frag
		return x
	}
	st := &cce.Structure{ID: 2, Table: cce.TableName{Schema: "public", Name: "t2"}}
	src := &fakeSource{items: []cce.Item{mk(1, false, 0), st, mk(2, true, 1)}}
	var res []Result
	seen := 0
	l := newLoop(f, src)
	l.OnStructure = func(*cce.Structure) (*Table, error) { seen++; return tbl(PathNet), nil }
	l.OnGroup = func(r Result) { res = append(res, r) }
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if seen != 1 || len(res) != 1 || res[0].Applied != 1 || f.lsn != 50 {
		t.Fatalf("seen %d %+v lsn %d", seen, res, f.lsn)
	}
}
