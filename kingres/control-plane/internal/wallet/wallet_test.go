// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package wallet

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// A reference store that applies transfers to maps, as a correct database would, and can be told to misbehave (the mutants of the checker).
type fakeDB struct {
	mu      sync.Mutex
	bal     map[int64]int64
	rows    []Row
	refs    map[string]bool
	failRef map[string]error // refs whose first attempt returns this error AFTER committing (a lost answer)
	hit     map[string]bool
}

func newFake(n int, initial int64) *fakeDB {
	d := &fakeDB{bal: map[int64]int64{}, refs: map[string]bool{}, failRef: map[string]error{}, hit: map[string]bool{}}
	for i := int64(1); i <= int64(n); i++ {
		d.bal[i] = initial
	}
	return d
}

type fakeConn struct{ d *fakeDB }

func (c fakeConn) Close() error { return nil }
func (c fakeConn) Transfer(_ context.Context, ref string, from, to, amount int64) error {
	d := c.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refs[ref] {
		return &sqlErr{"23505"}
	}
	d.refs[ref] = true
	d.bal[from] -= amount
	d.bal[to] += amount
	d.rows = append(d.rows, Row{ref, from, to, amount})
	if e, ok := d.failRef[ref]; ok && !d.hit[ref] {
		d.hit[ref] = true
		return e // committed, answer lost
	}
	return nil
}

type sqlErr struct{ code string }

func (e *sqlErr) Error() string    { return "sqlstate " + e.code }
func (e *sqlErr) SQLState() string { return e.code }

func runFake(t *testing.T, d *fakeDB, wallets int) []Op {
	t.Helper()
	cfg := Config{Wallets: wallets, Clients: 4, Rate: 200, Duration: 300 * time.Millisecond, Seed: 7}
	ops, err := Run(context.Background(), cfg, func(context.Context) (Conn, error) { return fakeConn{d}, nil }, time.Now())
	if err != nil || len(ops) == 0 {
		t.Fatalf("run: %v, %d ops", err, len(ops))
	}
	return ops
}

func TestCorrectRunPasses(t *testing.T) {
	d := newFake(20, 1000)
	ops := runFake(t, d, 20)
	r := Check(ops, d.rows, d.bal, 20, 1000)
	if r.Violations() != 0 || r.Acknowledged != len(ops) {
		t.Fatalf("a correct run must pass: %+v", r)
	}
}

func TestLostAnswerIsAcknowledgedByTheUniqueReference(t *testing.T) {
	d := newFake(20, 1000)
	d.failRef["7-0-1"] = errors.New("EOF")
	d.failRef["7-1-1"] = context.DeadlineExceeded
	ops := runFake(t, d, 20)
	r := Check(ops, d.rows, d.bal, 20, 1000)
	if r.Violations() != 0 || r.Unknown != 0 {
		t.Fatalf("a retry that meets its own reference is an acknowledgement, not a duplicate: %+v", r)
	}
	retried := 0
	for _, o := range ops {
		if o.Attempts > 1 {
			retried++
			if o.Outcome != OutcomeOK {
				t.Fatalf("retried transfer %s is %s", o.Ref, o.Outcome)
			}
		}
	}
	if retried == 0 {
		t.Fatal("no transfer was retried")
	}
}

func TestMutantsAreFound(t *testing.T) {
	base := func() ([]Op, *fakeDB) {
		d := newFake(20, 1000)
		return runFake(t, d, 20), d
	}
	t.Run("duplicate reference", func(t *testing.T) {
		ops, d := base()
		d.rows = append(d.rows, d.rows[0])
		if r := Check(ops, d.rows, d.bal, 20, 1000); r.DuplicateRefs != 1 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("missing acknowledged", func(t *testing.T) {
		ops, d := base()
		d.rows = d.rows[1:] // the row is gone, the balances still show it
		r := Check(ops, d.rows, d.bal, 20, 1000)
		if r.MissingAcknowledged != 1 || r.WrongBalances == 0 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("wrong individual balances with the same total", func(t *testing.T) {
		ops, d := base()
		d.bal[1] += 5
		d.bal[2] -= 5
		r := Check(ops, d.rows, d.bal, 20, 1000)
		if r.TotalMismatch || r.WrongBalances != 2 || r.Violations() == 0 {
			t.Fatalf("the total matches and the checker must still object: %+v", r)
		}
	})
	t.Run("refused but present", func(t *testing.T) {
		ops, d := base()
		ops[0].Outcome = OutcomeFail
		if r := Check(ops, d.rows, d.bal, 20, 1000); r.RefusedButPresent != 1 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("never sent", func(t *testing.T) {
		ops, d := base()
		d.rows = append(d.rows, Row{"ghost", 1, 2, 3})
		d.bal[1] -= 3
		d.bal[2] += 3
		if r := Check(ops, d.rows, d.bal, 20, 1000); r.NeverSent != 1 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("a wallet is missing", func(t *testing.T) {
		ops, d := base()
		delete(d.bal, 3)
		if r := Check(ops, d.rows, d.bal, 20, 1000); r.MissingWallets != 1 || !r.TotalMismatch {
			t.Fatalf("%+v", r)
		}
	})
}

func TestUnknownMayBeEitherWay(t *testing.T) {
	d := newFake(10, 100)
	ops := []Op{{Ref: "a", From: 1, To: 2, Amount: 5, Outcome: OutcomeUnknown}, {Ref: "b", From: 2, To: 3, Amount: 4, Outcome: OutcomeUnknown}}
	rows := []Row{{"a", 1, 2, 5}}
	d.bal[1], d.bal[2] = 95, 105
	r := Check(ops, rows, d.bal, 10, 100)
	if r.Violations() != 0 || r.UnknownPresent != 1 || r.UnknownAbsent != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestWindowAndRecover(t *testing.T) {
	var ops []Op
	sec := int64(1e9)
	// 10 ok per second from 0 to 20 s, except the seconds 10..13 which are empty
	for s := int64(0); s < 20; s++ {
		if s >= 10 && s < 14 {
			continue
		}
		for i := int64(0); i < 10; i++ {
			c := s*sec + i*sec/10 + 1
			ops = append(ops, Op{Outcome: OutcomeOK, Attempts: 1, InvokeNs: c - 2e6, CompleteNs: c, DueNs: c - 2e6})
		}
	}
	p := Window(ops, "before", 0, 10*sec)
	if p.OK != 100 || p.TPS != 10 || p.P50Ms < 1.9 || p.P50Ms > 2.1 {
		t.Fatalf("%+v", p)
	}
	r := Recover(ops, 2*sec, 10*sec, 20*sec)
	if r.RecoveredAfterS != 4 || r.NeverRecovered || r.BeforeRate != 10 || r.LongestGapMs < 3900 || r.LongestGapMs > 4100 {
		t.Fatalf("%+v", r)
	}
	if r.FirstOKAfterMs < 3900 || r.FirstOKAfterMs > 4100 || r.OutageEndMs < 3900 || r.OutageEndMs > 4100 {
		t.Fatalf("first ok after %v, outage end %v", r.FirstOKAfterMs, r.OutageEndMs)
	}
}
