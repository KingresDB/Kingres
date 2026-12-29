// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package wallet

import (
	"context"
	"errors"
	"strings"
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

// script is a connection that answers the attempts of one transfer with the listed errors (the last one repeats).
type script struct {
	errs []error
	i    int
}

func (s *script) Transfer(context.Context, string, int64, int64, int64) error {
	e := s.errs[s.i]
	if s.i < len(s.errs)-1 {
		s.i++
	}
	return e
}
func (s *script) Close() error { return nil }

func runScript(errs ...error) Op {
	s := &script{errs: errs}
	op := Op{Ref: "r", From: 1, To: 2, Amount: 1}
	cfg := Config{MaxAttempts: 3, OpTimeout: time.Second}
	attempt(context.Background(), cfg, func(context.Context) (Conn, error) { return s, nil }, s, &op)
	return op
}

// The classification of a transfer after its attempts (review of issue 119, L7): a definite refusal after an unanswered attempt is unknown, a
// unique-key hit after an unanswered attempt is an acknowledgement, a unique-key hit after a definite refusal stays a refusal.
func TestAttemptClassification(t *testing.T) {
	eof := errors.New("EOF")
	cases := []struct {
		name string
		errs []error
		want string
	}{
		{"unanswered, then serialization failures", []error{eof, &sqlErr{"40001"}}, OutcomeUnknown},
		{"serialization failure, then unique key", []error{&sqlErr{"40001"}, &sqlErr{"23505"}}, OutcomeFail},
		{"unanswered, then ok", []error{eof, nil}, OutcomeOK},
		{"unanswered, then unique key", []error{eof, &sqlErr{"23505"}}, OutcomeOK},
		{"unanswered every time", []error{eof}, OutcomeUnknown},
		{"serialization failure, then ok", []error{&sqlErr{"40001"}, nil}, OutcomeOK},
		{"admin shutdown, then unique key", []error{&sqlErr{"57P01"}, &sqlErr{"23505"}}, OutcomeOK},
		{"unclassified state every time", []error{&sqlErr{"53300"}}, OutcomeUnknown},
	}
	for _, c := range cases {
		if got := runScript(c.errs...).Outcome; got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

// A partial outage (one shard group of three) leaves the system-wide gap short and the rate at 60 percent: the longest gap alone says there was
// no outage; the disturbed figures and the 90 percent recovery say what happened.
func TestRecoverPartialOutage(t *testing.T) {
	sec := int64(1e9)
	var ops []Op
	for s := int64(0); s < 40; s++ {
		for i := int64(0); i < 10; i++ {
			c := s*sec + i*sec/10 + 1
			op := Op{From: i + 1, Outcome: OutcomeOK, Attempts: 1, InvokeNs: c - 2e6, CompleteNs: c}
			if s >= 10 && s < 25 && i%5 < 2 { // two in five transfers belong to the dead group: they wait, retry, and go through late
				op.Attempts = 2
				op.CompleteNs = c + 3*sec/10
			}
			if s >= 10 && s < 25 && i%5 == 0 && s%3 == 0 {
				op.Outcome = OutcomeUnknown
			}
			ops = append(ops, op)
		}
	}
	r := Recover(ops, 2*sec, 10*sec, 40*sec)
	if r.LongestGapMs > 1000 {
		t.Fatalf("the system-wide gap must stay short, it is %v ms", r.LongestGapMs)
	}
	if r.DisturbedCount == 0 || r.DisturbedUnknown == 0 || r.DisturbedUntilMs < 14000 || r.DisturbedUntilMs > 16000 || r.DisturbedWallets == 0 || r.AffectedShare <= 0 {
		t.Fatalf("a partial outage must show in the disturbed figures: %+v", r)
	}
	if r.Recovered90S < 14 {
		t.Fatalf("the rate stays under 90 percent until the group is back: %+v", r)
	}
}

func TestRecoverRefusesAnEventOutsideTheRun(t *testing.T) {
	ops := []Op{{Outcome: OutcomeOK, Attempts: 1, InvokeNs: 1, CompleteNs: 2e9}}
	// an event 1e5 s after the start (the result of a clock that read 0) used to panic in make([]int, n)
	if r := Recover(ops, 1e9, 1e5*1e9, 5e9); !r.OutOfRange {
		t.Fatalf("an event after the end of the run is out of range: %+v", r)
	}
	if r := Recover(ops, 1e9, -3e9, 5e9); !r.OutOfRange {
		t.Fatalf("an event before the start is out of range: %+v", r)
	}
}

// A retry that happens in normal operation must not stretch disturbed_until to the end of the run: the noise of the window before the event is measured and the
// second figure counts only seconds above twice that noise (review round 2, N8).
func TestRecoverNoiseBaseline(t *testing.T) {
	sec := int64(1e9)
	var ops []Op
	for s := int64(0); s < 60; s++ {
		for i := int64(0); i < 10; i++ {
			c := s*sec + i*sec/10 + 1
			op := Op{From: i + 1, Outcome: OutcomeOK, Attempts: 1, InvokeNs: c - 2e6, CompleteNs: c}
			if i == 0 && (s < 10 || s == 55) { // one retry a second before the event, and a stray one at the end
				op.Attempts = 2
			}
			if s >= 20 && s < 25 && i < 5 {
				op.Outcome = OutcomeFail
			}
			ops = append(ops, op)
		}
	}
	r := Recover(ops, 2*sec, 20*sec, 60*sec)
	if r.BeforeDisturbedPerS <= 0 {
		t.Fatalf("no noise measured: %+v", r)
	}
	if r.DisturbedUntilMs < 34000 {
		t.Fatalf("the raw figure sees the stray retry at 35 s: %+v", r)
	}
	if r.DisturbedUntilNoiseMs < 5000 || r.DisturbedUntilNoiseMs > 6000 {
		t.Fatalf("above-noise figure should end near 5 s: %+v", r)
	}
}

// A transfer acknowledged only through the duplicate key of its retry is counted apart from one with a COMMIT reply, also when it is missing.
func TestDirectAndInferredAcknowledgementsAreCountedApart(t *testing.T) {
	ops := []Op{
		{Ref: "a", From: 1, To: 2, Amount: 1, Outcome: OutcomeOK, Attempts: 1, CompleteNs: 1},
		{Ref: "b", From: 1, To: 2, Amount: 1, Outcome: OutcomeOK, Attempts: 2, Cause: CauseEarlierAttempt, CompleteNs: 2},
		{Ref: "c", From: 1, To: 2, Amount: 1, Outcome: OutcomeOK, Attempts: 2, Cause: CauseEarlierAttempt, CompleteNs: 3},
		{Ref: "d", From: 1, To: 2, Amount: 1, Outcome: OutcomeOK, Attempts: 2, CompleteNs: 4}, // a retry that committed: direct
	}
	rows := []Row{{Ref: "b", From: 1, To: 2, Amount: 1}}
	r := Check(ops, rows, map[int64]int64{1: 99, 2: 101}, 2, 100)
	if r.Acknowledged != 4 || r.AckDirect != 2 || r.AckInferred != 2 || r.MissingAcknowledged != 3 || r.MissingDirect != 2 || r.MissingInferred != 1 {
		t.Errorf("counts: %+v", r)
	}
	all := strings.Join(r.Examples, "\n")
	if !strings.Contains(all, "transfer c is missing (inferred") || !strings.Contains(all, "transfer a is missing (direct") {
		t.Errorf("examples do not say which: %s", all)
	}
	p := Window(ops, "w", 0, 10)
	if p.OK != 4 || p.OKDirect != 2 || p.OKInferred != 2 {
		t.Errorf("window: %+v", p)
	}
}
