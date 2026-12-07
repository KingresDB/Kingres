// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"fmt"
	"io"
	"sort"
	"sync"
	"sync/atomic"
)

// SimMutant names a defect of the simulated store that exactly one checker
// finding must catch. The empty value is the correct store.
type SimMutant string

// The mutants of the simulated store, one per workload. Each is the defect
// that the workload exists to find.
const (
	MutNone          SimMutant = ""
	MutAppendLost    SimMutant = "append_lost"    // an acknowledged insert is not stored (C3 lost_write)
	MutAppendDup     SimMutant = "append_dup"     // an insert is stored twice (C3 duplicate)
	MutAppendPhantom SimMutant = "append_phantom" // a failed insert is stored (C3 phantom)
	MutTwinHalf      SimMutant = "twin_half"      // only one row of a transaction is stored (C2 half_committed)
	MutBankLeak      SimMutant = "bank_leak"      // a transfer drops its amount (C2 bank_sum_off)
	MutSeqDup        SimMutant = "seq_dup"        // a sequence value is handed out twice (C5 seq_duplicate)
	MutLedgerMissing SimMutant = "ledger_missing" // an acknowledged row is not in the chain (C4)
	MutLedgerBroken  SimMutant = "ledger_broken"  // the chain does not verify (C4)
	MutLedgerShort   SimMutant = "ledger_short"   // the chain is shorter than the exported digest, no alert (C4)
	MutProbeLost     SimMutant = "probe_lost"     // an acknowledged probe write is not on the primary (C1 split_brain)
)

// SimMutants lists them all, for tests and the self-test.
var SimMutants = []SimMutant{MutAppendLost, MutAppendDup, MutAppendPhantom, MutTwinHalf, MutBankLeak, MutSeqDup, MutLedgerMissing, MutLedgerBroken, MutLedgerShort, MutProbeLost}

// simSQLError is an error that the simulated server answers with a SQLSTATE.
type simSQLError struct{ code string }

func (e simSQLError) Error() string    { return "simulated server error " + e.code }
func (e simSQLError) SQLState() string { return e.code }

// SimStore is a Store in memory. While its outage counter is above zero every
// operation fails as a lost connection without any effect. Every 11th append is
// applied and its answer is lost (an indeterminate result), every 13th twin
// transaction is rolled back with a serialization failure (a definite
// failure), so that a correct run exercises all three outcome classes.
type SimStore struct {
	mu     sync.Mutex
	mutant SimMutant
	down   *atomic.Int64

	appendVals []int64
	appendN    int
	twin       map[string]int
	twinN      int
	accounts   map[int]int64
	initial    int64
	transfers  int
	seq        map[int]int64
	seqCalls   map[int]int
	chain      []int64
	chainExp   int
	ledgerN    int
	probes     map[int64]bool
	probeN     int
}

// NewSimStore returns a store with the given number of accounts (each holding
// 1000) and an optional defect.
func NewSimStore(accounts int, m SimMutant) *SimStore {
	s := &SimStore{mutant: m, down: new(atomic.Int64), twin: map[string]int{}, accounts: map[int]int64{}, seq: map[int]int64{},
		seqCalls: map[int]int{}, probes: map[int64]bool{}}
	for i := 0; i < accounts; i++ {
		s.accounts[i] = 1000
		s.initial += 1000
	}
	return s
}

// Outage raises (delta 1) or lowers (delta -1) the outage counter.
func (s *SimStore) Outage(delta int64) { s.down.Add(delta) }

func (s *SimStore) gone() error {
	if s.down.Load() > 0 {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func (s *SimStore) Append(_ context.Context, v int64) error {
	if err := s.gone(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appendN++
	switch {
	case s.mutant == MutAppendLost && s.appendN%7 == 0:
		return nil // acknowledged, not stored
	case s.mutant == MutAppendPhantom && s.appendN%7 == 0:
		s.appendVals = append(s.appendVals, v)
		return simSQLError{"40001"} // reported as failed, stored
	case s.mutant == MutAppendDup && s.appendN%7 == 0:
		s.appendVals = append(s.appendVals, v)
	}
	s.appendVals = append(s.appendVals, v)
	if s.appendN%11 == 0 {
		return io.ErrUnexpectedEOF // applied, the answer is lost
	}
	return nil
}

func (s *SimStore) AppendFinal(context.Context) ([]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.appendVals...), nil
}

func (s *SimStore) TwinInsert(_ context.Context, key string) error {
	if err := s.gone(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.twinN++
	if s.twinN%13 == 0 {
		return simSQLError{"40001"} // rolled back
	}
	s.twin[key] = 2
	if s.mutant == MutTwinHalf && s.twinN%7 == 0 {
		s.twin[key] = 1
	}
	return nil
}

func (s *SimStore) TwinFinal(context.Context) (map[string]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.twin))
	for k, v := range s.twin {
		out[k] = v
	}
	return out, nil
}

func (s *SimStore) Transfer(_ context.Context, from, to int, amount int64) error {
	if err := s.gone(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.accounts[from]; !ok {
		return simSQLError{"23503"}
	}
	if _, ok := s.accounts[to]; !ok {
		return simSQLError{"23503"}
	}
	s.transfers++
	s.accounts[from] -= amount
	if !(s.mutant == MutBankLeak && s.transfers%5 == 0) {
		s.accounts[to] += amount
	}
	return nil
}

func (s *SimStore) BankFinal(context.Context) (int64, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum int64
	for _, v := range s.accounts {
		sum += v
	}
	return sum, s.initial, nil
}

func (s *SimStore) NextVal(_ context.Context, group int) (int64, error) {
	if err := s.gone(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seqCalls[group]++
	if s.mutant == MutSeqDup && s.seqCalls[group]%6 == 0 && s.seq[group] > 0 {
		return s.seq[group], nil // the last value again
	}
	s.seq[group]++
	return s.seq[group], nil
}

func (s *SimStore) LedgerInsert(_ context.Context, _ int, v int64) error {
	if err := s.gone(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ledgerN++
	if s.mutant == MutLedgerMissing && s.ledgerN%7 == 0 {
		return nil
	}
	s.chain = append(s.chain, v)
	return nil
}

func (s *SimStore) LedgerExport(context.Context, int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chainExp = len(s.chain)
	if s.mutant == MutLedgerShort {
		// the digest exported earlier covered rows that the final chain no longer has
		s.chainExp = len(s.chain) + 1000
	}
	return s.chainExp, nil
}

func (s *SimStore) LedgerFinal(context.Context, int) (LedgerChain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return LedgerChain{VerifyOK: s.mutant != MutLedgerBroken, Values: append([]int64(nil), s.chain...)}, nil
}

func (s *SimStore) Probe(_ context.Context, _ string, _ int, v int64) error {
	if err := s.gone(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.probeN++
	if s.mutant == MutProbeLost && s.probeN%5 == 0 {
		return nil
	}
	s.probes[v] = true
	return nil
}

func (s *SimStore) ProbeFinal(context.Context) ([]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int64, 0, len(s.probes))
	for v := range s.probes {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// DropAckedAppends wraps a store so that every n-th append is acknowledged and
// never sent: the mutant of the self-test of design 17.4, a client that
// acknowledges an insert that is not in the database. It works on any Store,
// the real one included, and the checker must report C3 lost_write.
func DropAckedAppends(inner Store, every int) Store {
	return &dropAppends{Store: inner, every: int64(every)}
}

type dropAppends struct {
	Store
	every int64
	n     atomic.Int64
}

func (d *dropAppends) Append(ctx context.Context, v int64) error {
	if d.every > 0 && d.n.Add(1)%d.every == 0 {
		return nil
	}
	return d.Store.Append(ctx, v)
}

// String names a mutant for messages.
func (m SimMutant) String() string {
	if m == MutNone {
		return "none"
	}
	return fmt.Sprint(string(m))
}

// StaleReads wraps a Dialer so that, after a few writes, a read of a key
// returns the version before the last acknowledged one: the mutant of the
// register workload, a standby or a deposed primary serving an old value. The
// stale-read check must report it.
func StaleReads(d Dialer) Dialer {
	st := &staleState{last: map[string]int64{}, prev: map[string]int64{}}
	return func(ctx context.Context) (Conn, error) {
		c, err := d(ctx)
		if err != nil {
			return nil, err
		}
		return &staleConn{Conn: c, st: st}, nil
	}
}

type staleState struct {
	mu         sync.Mutex
	last, prev map[string]int64
	writes     int
}

type staleConn struct {
	Conn
	st *staleState
}

func (c *staleConn) Write(ctx context.Context, key string, v int64) error {
	err := c.Conn.Write(ctx, key, v)
	if err == nil {
		c.st.mu.Lock()
		c.st.prev[key], c.st.last[key] = c.st.last[key], v
		c.st.writes++
		c.st.mu.Unlock()
	}
	return err
}

func (c *staleConn) Read(ctx context.Context, key string) (int64, error) {
	v, err := c.Conn.Read(ctx, key)
	if err != nil {
		return v, err
	}
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if p := c.st.prev[key]; c.st.writes > 3 && p > 0 && p < v {
		return p, nil
	}
	return v, nil
}
