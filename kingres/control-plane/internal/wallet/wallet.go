// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package wallet is the transfer workload W9 of the comparison campaign (issue 119): wallets with a balance, transfers between two wallets that each
// carry a unique reference, a schedule per client with one transfer in flight at a time (a closed loop per client, paced), and the invariant checks that catch what a total cannot: a duplicate reference, an
// acknowledged transfer that is missing, a transfer that was refused and exists, a transfer nobody sent, and a balance that differs from the sum of the
// transfers that touch the wallet (even when the total over all wallets still matches).
//
// The package has no database driver: a Conn is one connection that can apply a transfer in one transaction, and the checker works on the rows that the
// caller read back. The PostgreSQL implementation is in pgx.go.
package wallet

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// Outcomes of one transfer, after its attempts.
const (
	OutcomeOK      = "ok"      // acknowledged: the COMMIT returned (direct), or a retry met the unique reference of an earlier attempt (inferred, Cause = CauseEarlierAttempt)
	OutcomeFail    = "fail"    // every attempt was refused by the server before any commit: the transfer must not exist
	OutcomeUnknown = "unknown" // an attempt ended without an answer (lost connection, timeout) and no later attempt settled it: it may or may not exist
)

// CauseEarlierAttempt marks an inferred acknowledgement: no COMMIT reply reached the client; a retry met the unique key of its own reference. It says the row existed on
// the server that answered the retry, not that any client was ever told of a successful COMMIT. Direct and inferred acknowledgements are counted apart everywhere.
const CauseEarlierAttempt = "committed_by_earlier_attempt"

// Conn is one connection of a client.
type Conn interface {
	// Transfer moves amount from one wallet to another and records the reference, in one transaction.
	Transfer(ctx context.Context, ref string, from, to, amount int64) error
	Close() error
}

// Dialer opens a connection (several hosts, the read-write attribute and the load balancing are its business).
type Dialer func(ctx context.Context) (Conn, error)

// Op is one transfer as the client saw it. Times are nanoseconds on the monotonic clock of the run, from its start.
type Op struct {
	Ref        string `json:"ref"`
	Client     int    `json:"client"`
	From       int64  `json:"from"`
	To         int64  `json:"to"`
	Amount     int64  `json:"amount"`
	DueNs      int64  `json:"due_ns"`      // when the schedule of its client wanted it to start
	InvokeNs   int64  `json:"invoke_ns"`   // when its first attempt started
	CompleteNs int64  `json:"complete_ns"` // when the last attempt ended
	Attempts   int    `json:"attempts"`
	Outcome    string `json:"outcome"`
	SQLState   string `json:"sqlstate,omitempty"` // of the last attempt that failed
	Cause      string `json:"cause,omitempty"`
}

// Inferred says that the acknowledgement was inferred from the duplicate-key reply of a retry; an OK transfer that is not inferred had a direct COMMIT reply.
func (o Op) Inferred() bool { return o.Outcome == OutcomeOK && o.Cause == CauseEarlierAttempt }

// Config of a run.
type Config struct {
	Wallets     int
	Clients     int
	Rate        float64 // transfers per second per client, paced by a schedule, one in flight per client; 0 means as fast as the client can go
	Duration    time.Duration
	OpTimeout   time.Duration
	MaxAttempts int // attempts per transfer, the first included (default 3)
	Seed        uint64
	RunID       string          // part of every reference: a transfer of another run (a load left running by mistake) is then not taken for one of this run
	Stop        <-chan struct{} // closed to end the load early: the clients start no new transfer and finish the one in hand
}

func (c *Config) defaults() error {
	if c.Wallets < 2 || c.Clients < 1 || c.Duration <= 0 {
		return fmt.Errorf("wallet: need at least 2 wallets, 1 client and a positive duration")
	}
	if c.OpTimeout <= 0 {
		c.OpTimeout = 5 * time.Second
	}
	if c.MaxAttempts < 1 {
		c.MaxAttempts = 3
	}
	if c.RunID == "" {
		c.RunID = fmt.Sprint(c.Seed)
	}
	return nil
}

// Run drives the clients until the duration ends and returns every transfer, in the order of their invocation. start is the start of the monotonic clock.
func Run(ctx context.Context, cfg Config, dial Dialer, start time.Time) ([]Op, error) {
	if err := cfg.defaults(); err != nil {
		return nil, err
	}
	var mu sync.Mutex
	var ops []Op
	var wg sync.WaitGroup
	end := start.Add(cfg.Duration)
	for c := 0; c < cfg.Clients; c++ {
		wg.Add(1)
		go func(c int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(cfg.Seed, uint64(c)+1))
			var conn Conn
			defer func() {
				if conn != nil {
					conn.Close()
				}
			}()
			var interval time.Duration
			if cfg.Rate > 0 {
				interval = time.Duration(float64(time.Second) / cfg.Rate)
			}
			due := start.Add(time.Duration(rng.Int64N(int64(interval) + 1))) // the clients do not start in step
			for seq := 0; ; seq++ {
				if interval > 0 {
					if d := time.Until(due); d > 0 {
						time.Sleep(d)
					}
				} else {
					due = time.Now()
				}
				if time.Now().After(end) || ctx.Err() != nil || stopped(cfg.Stop) {
					return
				}
				from := rng.Int64N(int64(cfg.Wallets)) + 1
				to := rng.Int64N(int64(cfg.Wallets-1)) + 1
				if to >= from {
					to++
				}
				op := Op{Ref: fmt.Sprintf("%s-%d-%d", cfg.RunID, c, seq), Client: c, From: from, To: to, Amount: rng.Int64N(100) + 1,
					DueNs: int64(due.Sub(start))}
				op.InvokeNs = int64(time.Since(start))
				conn = attempt(ctx, cfg, dial, conn, &op)
				op.CompleteNs = int64(time.Since(start))
				mu.Lock()
				ops = append(ops, op)
				mu.Unlock()
				if interval > 0 {
					due = due.Add(interval)
				}
			}
		}(c)
	}
	wg.Wait()
	sort.Slice(ops, func(i, j int) bool { return ops[i].InvokeNs < ops[j].InvokeNs })
	return ops, nil
}

func stopped(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// attempt runs the attempts of one transfer and fills the outcome. It returns the connection to keep (nil when the next attempt must dial).
func attempt(ctx context.Context, cfg Config, dial Dialer, conn Conn, op *Op) Conn {
	sawInfo := false
	for a := 1; a <= cfg.MaxAttempts; a++ {
		op.Attempts = a
		actx, cancel := context.WithTimeout(ctx, cfg.OpTimeout)
		var err error
		if conn == nil {
			conn, err = dial(actx)
			if err != nil {
				err = &chaos.NotSentError{Err: err}
				conn = nil
			}
		}
		if err == nil {
			err = conn.Transfer(actx, op.Ref, op.From, op.To, op.Amount)
		}
		cancel()
		t, sqlstate, cause := chaos.Classify(err)
		switch {
		case t == chaos.OK:
			op.Outcome, op.SQLState, op.Cause = OutcomeOK, "", ""
			return conn
		case sqlstate == "23505" && sawInfo:
			// the unique reference of an earlier attempt that ended without an answer: that attempt did commit, this one rolled back
			op.Outcome, op.SQLState, op.Cause = OutcomeOK, "", CauseEarlierAttempt
			return conn
		case t == chaos.Fail:
			op.SQLState, op.Cause = sqlstate, cause
			if sawInfo {
				op.Outcome = OutcomeUnknown
			} else {
				op.Outcome = OutcomeFail
			}
		default:
			sawInfo = true
			op.Outcome, op.SQLState, op.Cause = OutcomeUnknown, sqlstate, cause
			if conn != nil { // the connection may be gone or in the middle of something
				conn.Close()
				conn = nil
			}
		}
		if a < cfg.MaxAttempts {
			time.Sleep(time.Duration(a) * 100 * time.Millisecond)
		}
	}
	return conn
}

// Row of the transfers table, as read back.
type Row struct {
	Ref    string
	From   int64
	To     int64
	Amount int64
}

// Result of the checks. A check that is not zero is a violation; the lists hold the first examples only.
type Result struct {
	Wallets             int      `json:"wallets"`
	TransfersSent       int      `json:"transfers_sent"`
	Acknowledged        int      `json:"acknowledged"`
	AckDirect           int      `json:"acknowledged_direct"`   // the COMMIT reply reached the client
	AckInferred         int      `json:"acknowledged_inferred"` // inferred from the duplicate-key reply of a retry
	Refused             int      `json:"refused"`
	Unknown             int      `json:"unknown"`
	TransferRows        int      `json:"transfer_rows"`
	TotalExpected       int64    `json:"total_expected"`
	TotalFound          int64    `json:"total_found"`
	TotalMismatch       bool     `json:"total_mismatch"`
	DuplicateRefs       int      `json:"duplicate_refs"`
	MissingAcknowledged int      `json:"missing_acknowledged"`
	MissingDirect       int      `json:"missing_acknowledged_direct"`
	MissingInferred     int      `json:"missing_acknowledged_inferred"`
	AcknowledgedChanged int      `json:"acknowledged_changed"`
	RefusedButPresent   int      `json:"refused_but_present"`
	UnknownPresent      int      `json:"unknown_present"`
	UnknownAbsent       int      `json:"unknown_absent"`
	NeverSent           int      `json:"never_sent"`
	WrongBalances       int      `json:"wrong_balances"`
	MissingWallets      int      `json:"missing_wallets"`
	Examples            []string `json:"examples,omitempty"`
}

// Violations is the number of findings that make a run fail the correctness check (unknown outcomes are allowed either way and are only counted).
func (r Result) Violations() int {
	n := r.DuplicateRefs + r.MissingAcknowledged + r.AcknowledgedChanged + r.RefusedButPresent + r.NeverSent + r.WrongBalances + r.MissingWallets
	if r.TotalMismatch {
		n++
	}
	return n
}

// Check compares what the clients saw with what the database holds. balances is wallet id to balance; rows is the transfers table; initial is the
// balance every wallet started with.
func Check(ops []Op, rows []Row, balances map[int64]int64, wallets int, initial int64) Result {
	r := Result{Wallets: wallets, TransfersSent: len(ops), TransferRows: len(rows), TotalExpected: int64(wallets) * initial}
	ex := func(f string, a ...any) {
		if len(r.Examples) < 20 {
			r.Examples = append(r.Examples, fmt.Sprintf(f, a...))
		}
	}
	byRef := make(map[string]Op, len(ops))
	for _, o := range ops {
		byRef[o.Ref] = o
		switch o.Outcome {
		case OutcomeOK:
			r.Acknowledged++
			if o.Inferred() {
				r.AckInferred++
			} else {
				r.AckDirect++
			}
		case OutcomeFail:
			r.Refused++
		default:
			r.Unknown++
		}
	}
	seen := make(map[string]Row, len(rows))
	delta := make(map[int64]int64, wallets)
	for _, row := range rows {
		if _, dup := seen[row.Ref]; dup {
			r.DuplicateRefs++
			ex("duplicate reference %s", row.Ref)
			continue // a duplicate does not move a balance twice in the expectation: it is a finding of its own
		}
		seen[row.Ref] = row
		delta[row.From] -= row.Amount
		delta[row.To] += row.Amount
		o, sent := byRef[row.Ref]
		switch {
		case !sent:
			r.NeverSent++
			ex("transfer %s is in the table and was never sent", row.Ref)
		case o.From != row.From || o.To != row.To || o.Amount != row.Amount:
			r.AcknowledgedChanged++
			ex("transfer %s differs from what was sent (%d->%d %d, found %d->%d %d)", row.Ref, o.From, o.To, o.Amount, row.From, row.To, row.Amount)
		case o.Outcome == OutcomeFail:
			r.RefusedButPresent++
			ex("transfer %s was refused (%s) and exists", row.Ref, o.SQLState)
		case o.Outcome == OutcomeUnknown:
			r.UnknownPresent++
		}
	}
	for _, o := range ops {
		if _, ok := seen[o.Ref]; ok {
			continue
		}
		switch o.Outcome {
		case OutcomeOK:
			r.MissingAcknowledged++
			if o.Inferred() {
				r.MissingInferred++
				ex("acknowledged transfer %s is missing (inferred from a duplicate-key reply, no COMMIT reply)", o.Ref)
			} else {
				r.MissingDirect++
				ex("acknowledged transfer %s is missing (direct COMMIT reply)", o.Ref)
			}
		case OutcomeUnknown:
			r.UnknownAbsent++
		}
	}
	for id := int64(1); id <= int64(wallets); id++ {
		b, ok := balances[id]
		if !ok {
			r.MissingWallets++
			ex("wallet %d is missing", id)
			continue
		}
		r.TotalFound += b
		if want := initial + delta[id]; b != want {
			r.WrongBalances++
			ex("wallet %d holds %d, the transfers say %d", id, b, want)
		}
	}
	r.TotalMismatch = r.TotalFound != r.TotalExpected
	return r
}
