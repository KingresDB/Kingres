// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// fakeConn emulates the coordinator for the applier: a progress row, the guard of the fence (a not-null violation when it fails), COMMIT and ROLLBACK. It records the
// batches and the plain statements. Errors are injected by failBatch (the next batches, by error) and affect (rows affected per statement).
type fakeConn struct {
	mu sync.Mutex

	lsn       uint64
	term, seq int64
	stagedLSN uint64
	stagedSeq int64
	inTx      bool
	batches   [][]string
	plain     []string
	commits   int
	rollbacks int
	failBatch []error                            // consumed one per batch: the error is returned by the statement named in failAt (default the first data statement)
	failAt    string                             // prefix of the statement that fails (default "INSERT")
	affect    func(sql string, args []any) int64 // nil: the number of elements of the first slice argument
	commitErr error
	moveRowTo func(c *fakeConn) // called before the next fence read: another applier moves the row
}

func newFake(lsn uint64, term int64) *fakeConn { return &fakeConn{lsn: lsn, term: term} }

func (f *fakeConn) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plain = append(f.plain, sql)
	switch sql {
	case "COMMIT":
		if f.commitErr != nil {
			return pgconn.CommandTag{}, f.commitErr
		}
		f.lsn, f.seq = f.stagedLSN, f.stagedSeq
		f.commits++
		f.inTx = false
	case "ROLLBACK":
		f.rollbacks++
		f.inTx = false
	}
	return pgconn.NewCommandTag("OK"), nil
}

func (f *fakeConn) SendBatch(_ context.Context, b *pgx.Batch) pgx.BatchResults {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := &fakeResults{}
	var inject error
	if len(f.failBatch) > 0 && batchHas(b, f.failAt) {
		inject, f.failBatch = f.failBatch[0], f.failBatch[1:]
	}
	at := f.failAt
	if at == "" {
		at = "INSERT"
	}
	var names []string
	var failed error
	for _, q := range b.QueuedQueries {
		names = append(names, q.SQL)
		res := fakeResult{}
		switch {
		case failed != nil:
			res.err = failed
		case strings.HasPrefix(q.SQL, "SELECT commit_lsn"):
			if f.moveRowTo != nil {
				f.moveRowTo(f)
				f.moveRowTo = nil
			}
			res.row = &fakeRow{lsn: lsnText(f.lsn), term: f.term, seq: f.seq}
		case strings.HasPrefix(q.SQL, "UPDATE kingres_transfer.progress"):
			// the guard of PGTransferStore.FenceLast: prev position, the applier's term, the sequence that was read
			next, prev, term, pseq := q.Arguments[0].(string), q.Arguments[2].(string), q.Arguments[3].(int64), q.Arguments[4].(int64)
			p, _ := parseLSN(prev)
			if p != f.lsn || term != f.term || pseq != f.seq {
				res.err = &pgconn.PgError{Code: "23502", Message: "null value in column commit_lsn"}
				failed = res.err
			} else {
				f.stagedLSN, _ = parseLSN(next)
				f.stagedSeq = f.seq + 1
				res.tag = pgconn.NewCommandTag("UPDATE 1")
			}
		case inject != nil && strings.HasPrefix(q.SQL, at):
			res.err = inject
			failed = inject
		case strings.HasPrefix(q.SQL, "INSERT") || strings.HasPrefix(q.SQL, "DELETE") || strings.HasPrefix(q.SQL, "UPDATE") || strings.HasPrefix(q.SQL, "TRUNCATE"):
			n := int64(0)
			if f.affect != nil {
				n = f.affect(q.SQL, q.Arguments)
			} else {
				for _, a := range q.Arguments {
					if v := reflect.ValueOf(a); v.Kind() == reflect.Slice {
						n = int64(v.Len())
						break
					}
				}
			}
			res.tag = pgconn.NewCommandTag("OK " + itoa(n))
		default:
			res.tag = pgconn.NewCommandTag("OK")
		}
		r.res = append(r.res, res)
	}
	f.batches = append(f.batches, names)
	return r
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

type fakeRow struct {
	lsn       string
	term, seq int64
}

func (r *fakeRow) Scan(dest ...any) error {
	*dest[0].(*string), *dest[1].(*int64), *dest[2].(*int64) = r.lsn, r.term, r.seq
	return nil
}

type fakeResult struct {
	tag pgconn.CommandTag
	err error
	row *fakeRow
}

type fakeResults struct {
	res []fakeResult
	i   int
}

func (r *fakeResults) next() fakeResult {
	if r.i >= len(r.res) {
		return fakeResult{err: errors.New("fake: more results read than queued")}
	}
	x := r.res[r.i]
	r.i++
	return x
}

func (r *fakeResults) Exec() (pgconn.CommandTag, error) { x := r.next(); return x.tag, x.err }
func (r *fakeResults) Query() (pgx.Rows, error)         { return nil, errors.New("fake: Query") }
func (r *fakeResults) QueryRow() pgx.Row {
	x := r.next()
	if x.err != nil {
		return errRow{x.err}
	}
	return x.row
}
func (r *fakeResults) Close() error {
	for ; r.i < len(r.res); r.i++ {
		if r.res[r.i].err != nil {
			return r.res[r.i].err
		}
	}
	return nil
}

type errRow struct{ err error }

func (e errRow) Scan(...any) error { return e.err }

// fakeSource serves items, then io.EOF (or err when set), and records the acknowledgements.
type fakeSource struct {
	mu    sync.Mutex
	items []cce.Item
	err   error // returned after the items instead of io.EOF
	block bool  // after the items wait for the context
	acks  []uint64
}

func (s *fakeSource) Hello() cce.Hello { return cce.Hello{} }
func (s *fakeSource) Close() error     { return nil }
func (s *fakeSource) Next(ctx context.Context) (cce.Item, error) {
	s.mu.Lock()
	if len(s.items) > 0 {
		it := s.items[0]
		s.items = s.items[1:]
		s.mu.Unlock()
		return it, nil
	}
	s.mu.Unlock()
	if s.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.err != nil {
		return nil, s.err
	}
	return nil, io.EOF
}
func (s *fakeSource) Ack(_ context.Context, up uint64) error {
	s.mu.Lock()
	s.acks = append(s.acks, up)
	s.mu.Unlock()
	return nil
}

func lsnTxn(lsn uint64, seq uint64, id int64) *cce.Txn {
	ev := cce.Event{Op: cce.OpInsert, StructureID: 1, After: row(itoa(id), "a", "b")}
	return &cce.Txn{ID: itoa(id), Position: cce.PostgresPosition(lsn), Seq: seq, Events: []cce.Event{ev}, Final: true}
}

func newApplier(f *fakeConn) *Applier {
	return &Applier{Planner: &Planner{Tables: map[int]*Table{1: tbl(PathNet)}}, Store: PGTransferStore{TransferID: 7}, Role: "alice", Term: f.term}
}

var _ = time.Second

func (r *fakeResults) Tx() pgx.Tx { return nil }

func batchHas(b *pgx.Batch, prefix string) bool {
	if prefix == "" {
		prefix = "INSERT"
	}
	for _, q := range b.QueuedQueries {
		if strings.HasPrefix(q.SQL, prefix) {
			return true
		}
	}
	return false
}
