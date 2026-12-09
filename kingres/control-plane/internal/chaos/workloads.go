// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"sync"
	"time"
)

// The chaos workloads other than H-mono (design 12.8): H-append, H-twin,
// H-bank, H-seq, H-ledger and H-probe. Each issues operations on the same
// open-loop schedule as the register workload, records them with the Recorder
// and, at the end of the run, reads the final state through the Store and
// turns it into the observation that the checker of 13.3 to 13.7 wants. The
// database is behind the Store interface: the real one runs SQL against the
// entry point of the cluster, the simulated one (simstore.go) lives in memory.

// LedgerChain is the final state of the ledger of one group as the offline
// verification reads it.
type LedgerChain struct {
	VerifyOK bool
	// Values are the values of the rows in the chain, in chain order.
	Values []int64
	// Alert is true when ledgerChainDiverged was raised.
	Alert bool
}

// ProbeTarget is one instance that H-probe writes to through its own port.
type ProbeTarget struct {
	Host  string
	Group int
}

// Store is the database side of the workloads. It is safe for concurrent
// use; it owns its connections and reconnects by itself. A statement that the
// server answered with an error before any commit returns an error with a
// SQLSTATE (see Classify); a lost connection returns an error that Classify
// reads as info. A failed dial returns a *NotSentError.
type Store interface {
	// Append inserts value into the distributed table of H-append.
	Append(ctx context.Context, value int64) error
	// AppendFinal reads every value of the table (one entry per row).
	AppendFinal(ctx context.Context) ([]int64, error)
	// TwinInsert writes two rows with the key, in two groups, with two-phase commit.
	TwinInsert(ctx context.Context, key string) error
	// TwinFinal returns how many of its rows exist, per key.
	TwinFinal(ctx context.Context) (map[string]int, error)
	// Transfer moves amount between two accounts of different groups.
	Transfer(ctx context.Context, from, to int, amount int64) error
	// BankFinal returns the sum of the balances and the initial sum.
	BankFinal(ctx context.Context) (sum, initial int64, err error)
	// NextVal takes the next value of the sequence of a group and stores it
	// under a unique index in the same transaction.
	NextVal(ctx context.Context, group int) (int64, error)
	// LedgerInsert inserts value into the ledger table of a group.
	LedgerInsert(ctx context.Context, group int, value int64) error
	// LedgerExport exports the digest of the group's chain to the client
	// machine and returns the chain length at that moment.
	LedgerExport(ctx context.Context, group int) (int, error)
	// LedgerFinal reads and verifies the chain of the group at the end.
	LedgerFinal(ctx context.Context, group int) (LedgerChain, error)
	// Probe writes value through the instance's own port with a short
	// statement timeout.
	Probe(ctx context.Context, host string, group int, value int64) error
	// ProbeFinal returns the probe values present on the surviving primaries.
	ProbeFinal(ctx context.Context) ([]int64, error)
}

// AllChaosWorkloads lists the workloads of this file in a fixed order.
var AllChaosWorkloads = []string{WAppend, WTwin, WBank, WSeq, WLedger, WProbe}

// SuiteConfig describes one run of the workloads other than H-mono.
type SuiteConfig struct {
	// Workloads to run; empty means AllChaosWorkloads.
	Workloads []string
	// Clients per workload (H-probe has one lane per target instead).
	Clients int
	// Rate is the operations per second of one client, open loop.
	Rate float64
	// ProbeRate is the probes per second of one instance (design: 1).
	ProbeRate float64
	Duration  time.Duration
	OpTimeout time.Duration
	Seed      uint64
	Groups    int
	Accounts  int
	// LedgerGroup is the one group that H-ledger writes to.
	LedgerGroup int
	Probes      []ProbeTarget
	Host        string
}

// Tier 0 caps of design 5.3 rule 5 as the suite enforces them: at most 16
// clients and at most 200 operations per second for any one load.
const (
	maxSuiteClients = 16
	maxLoadRate     = 200.0
)

func (c SuiteConfig) workloads() []string {
	if len(c.Workloads) == 0 {
		return AllChaosWorkloads
	}
	return c.Workloads
}

func (c SuiteConfig) has(w string) bool {
	for _, x := range c.workloads() {
		if x == w {
			return true
		}
	}
	return false
}

func (c SuiteConfig) validate() error {
	known := map[string]bool{}
	for _, w := range AllChaosWorkloads {
		known[w] = true
	}
	for _, w := range c.workloads() {
		if !known[w] {
			return fmt.Errorf("suite: unknown workload %q", w)
		}
	}
	switch {
	case c.Clients < 1 || c.Clients > maxSuiteClients:
		return fmt.Errorf("suite: %d clients (1 to %d)", c.Clients, maxSuiteClients)
	case c.Rate <= 0 || c.Rate*float64(c.Clients) > maxLoadRate:
		return fmt.Errorf("suite: %d clients at %.1f per second give %.1f per second per load (at most %.0f)", c.Clients, c.Rate, c.Rate*float64(c.Clients), maxLoadRate)
	case c.Duration <= 0 || c.OpTimeout <= 0:
		return errors.New("suite: duration and operation timeout must be positive")
	case c.Groups < 1:
		return errors.New("suite: at least one group")
	case c.has(WBank) && c.Accounts < 2:
		return errors.New("suite: H-bank needs at least two accounts")
	case c.has(WLedger) && (c.LedgerGroup < 0 || c.LedgerGroup >= c.Groups):
		return fmt.Errorf("suite: ledger group %d outside 0..%d", c.LedgerGroup, c.Groups-1)
	case c.has(WProbe) && len(c.Probes) == 0:
		return errors.New("suite: H-probe needs at least one instance")
	case c.has(WProbe) && (c.ProbeRate <= 0 || c.ProbeRate > 10):
		return errors.New("suite: the probe rate is in (0, 10] per second per instance")
	}
	return nil
}

// planned is one operation a lane decided to issue.
type planned struct {
	workload, op, key string
	value             int64
	group             int
	host              string
	do                func(ctx context.Context) (int64, error)
}

type lane struct {
	rate float64
	next func(n int, rng *rand.Rand) planned
}

// laneValue makes a value that no other lane and no other operation of the
// same lane uses: the lane in the high bits, the operation number in the low.
func laneValue(lane, n int) int64 { return int64(lane+1)<<32 | int64(n+1) }

// Suite runs the workloads of one run and reads their final state.
type Suite struct {
	cfg   SuiteConfig
	store Store
	rec   *Recorder

	mu       sync.Mutex
	exported map[int]int // group -> chain length exported before the run
	started  bool
}

// NewSuite validates the configuration.
func NewSuite(cfg SuiteConfig, st Store, rec *Recorder) (*Suite, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &Suite{cfg: cfg, store: st, rec: rec, exported: map[int]int{}}, nil
}

// lanes builds the lanes of the enabled workloads; the index of a lane in the
// returned slice is the client number written to the history.
func (s *Suite) lanes() []lane {
	var out []lane
	st := s.store
	cfg := s.cfg
	for _, w := range cfg.workloads() {
		switch w {
		case WAppend:
			for i := 0; i < cfg.Clients; i++ {
				id := len(out)
				out = append(out, lane{cfg.Rate, func(n int, _ *rand.Rand) planned {
					v := laneValue(id, n)
					return planned{workload: WAppend, op: "insert", key: fmt.Sprintf("c%d", id), value: v, host: cfg.Host,
						do: func(ctx context.Context) (int64, error) { return 0, st.Append(ctx, v) }}
				}})
			}
		case WTwin:
			for i := 0; i < cfg.Clients; i++ {
				id := len(out)
				out = append(out, lane{cfg.Rate, func(n int, _ *rand.Rand) planned {
					k := fmt.Sprintf("t%d-%d", id, n)
					return planned{workload: WTwin, op: "write", key: k, host: cfg.Host,
						do: func(ctx context.Context) (int64, error) { return 0, st.TwinInsert(ctx, k) }}
				}})
			}
		case WBank:
			for i := 0; i < cfg.Clients; i++ {
				out = append(out, lane{cfg.Rate, func(_ int, rng *rand.Rand) planned {
					from := rng.IntN(cfg.Accounts)
					to := from
					for tries := 0; tries < 64 && (to == from || (cfg.Groups > 1 && (to-from)%cfg.Groups == 0)); tries++ {
						to = rng.IntN(cfg.Accounts)
					}
					if to == from {
						to = (from + 1) % cfg.Accounts
					}
					amt := int64(1 + rng.IntN(10))
					return planned{workload: WBank, op: "transfer", key: fmt.Sprintf("%d>%d", from, to), value: amt, host: cfg.Host,
						do: func(ctx context.Context) (int64, error) { return 0, st.Transfer(ctx, from, to, amt) }}
				}})
			}
		case WSeq:
			for i := 0; i < cfg.Clients; i++ {
				g := len(out) % cfg.Groups
				out = append(out, lane{cfg.Rate, func(int, *rand.Rand) planned {
					return planned{workload: WSeq, op: "nextval", group: g, host: cfg.Host,
						do: func(ctx context.Context) (int64, error) { return st.NextVal(ctx, g) }}
				}})
			}
		case WLedger:
			for i := 0; i < cfg.Clients; i++ {
				id := len(out)
				out = append(out, lane{cfg.Rate, func(n int, _ *rand.Rand) planned {
					v := laneValue(id, n)
					return planned{workload: WLedger, op: "insert", key: fmt.Sprintf("c%d", id), value: v, group: cfg.LedgerGroup, host: cfg.Host,
						do: func(ctx context.Context) (int64, error) { return 0, st.LedgerInsert(ctx, cfg.LedgerGroup, v) }}
				}})
			}
		case WProbe:
			for _, p := range cfg.Probes {
				id := len(out)
				out = append(out, lane{cfg.ProbeRate, func(n int, _ *rand.Rand) planned {
					v := laneValue(id, n)
					return planned{workload: WProbe, op: "write", key: p.Host, value: v, group: p.Group, host: p.Host,
						do: func(ctx context.Context) (int64, error) { return 0, st.Probe(ctx, p.Host, p.Group, v) }}
				}})
			}
		}
	}
	return out
}

// Run exports the ledger digest, then runs every lane open loop for the
// duration of the configuration. It returns when the duration is over or the
// context ends. Operations in flight at the end are recorded as they complete.
func (s *Suite) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("suite: already run")
	}
	s.started = true
	s.mu.Unlock()
	if s.cfg.has(WLedger) {
		n, err := s.store.LedgerExport(ctx, s.cfg.LedgerGroup)
		if err != nil {
			return fmt.Errorf("suite: export of the ledger digest: %w", err)
		}
		s.mu.Lock()
		s.exported[s.cfg.LedgerGroup] = n
		s.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Duration)
	defer cancel()
	var wg sync.WaitGroup
	for i, ln := range s.lanes() {
		wg.Add(1)
		go func(i int, ln lane) {
			defer wg.Done()
			s.runLane(ctx, i, ln)
		}(i, ln)
	}
	wg.Wait()
	return nil
}

func (s *Suite) runLane(ctx context.Context, id int, ln lane) {
	rng := rand.New(rand.NewPCG(s.cfg.Seed, uint64(id)+1000))
	interval := time.Duration(float64(time.Second) / ln.rate)
	due := time.Now().Add(time.Duration(rng.Int64N(int64(interval))))
	for n := 0; ; n++ {
		if wait := time.Until(due); wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		} else if -wait > interval {
			s.rec.NoteLate()
		}
		if ctx.Err() != nil {
			return
		}
		due = due.Add(interval)
		p := ln.next(n, rng)
		done := s.rec.Begin(id, p.workload, p.op, p.key, p.value, p.host, p.group)
		octx, ocancel := context.WithTimeout(context.Background(), s.cfg.OpTimeout)
		v, err := p.do(octx)
		ocancel()
		done(v, err)
	}
}

// Finals reads the final state of every enabled workload and returns the
// observations that the checker needs. It reads what it can: the observations
// that were read are returned together with an error that names the ones that
// were not (the checker then reports the missing observation, so a run whose
// final read failed does not pass).
func (s *Suite) Finals(ctx context.Context, atMs int64) ([]Record, error) {
	var obs []Record
	var errs []error
	fail := func(w string, err error) { errs = append(errs, fmt.Errorf("final read of %s: %w", w, err)) }
	c := s.cfg
	if c.has(WAppend) {
		if v, err := s.store.AppendFinal(ctx); err != nil {
			fail(WAppend, err)
		} else {
			obs = append(obs, MakeObs(ObsAppendFinal, atMs, AppendFinalObs{Values: v}))
		}
	}
	if c.has(WTwin) {
		if r, err := s.store.TwinFinal(ctx); err != nil {
			fail(WTwin, err)
		} else {
			obs = append(obs, MakeObs(ObsTwinFinal, atMs, TwinFinalObs{Rows: r}))
		}
	}
	if c.has(WBank) {
		if sum, init, err := s.store.BankFinal(ctx); err != nil {
			fail(WBank, err)
		} else {
			obs = append(obs, MakeObs(ObsBankFinal, atMs, BankFinalObs{Sum: sum, Initial: init}))
		}
	}
	if c.has(WProbe) {
		if v, err := s.store.ProbeFinal(ctx); err != nil {
			fail(WProbe, err)
		} else {
			obs = append(obs, MakeObs(ObsProbeFinal, atMs, ProbeFinalObs{Present: v}))
		}
	}
	if c.has(WLedger) {
		ch, err := s.store.LedgerFinal(ctx, c.LedgerGroup)
		if err != nil {
			fail(WLedger, err)
		} else {
			present := map[int64]bool{}
			for _, v := range ch.Values {
				present[v] = true
			}
			missing := 0
			for _, op := range s.rec.opsOf(WLedger) {
				if op.Type == OK && !present[op.Value] {
					missing++
				}
			}
			s.mu.Lock()
			exported := s.exported[c.LedgerGroup]
			s.mu.Unlock()
			obs = append(obs, MakeObs(ObsLedger, atMs, LedgerObs{Group: c.LedgerGroup, VerifyOK: ch.VerifyOK, ChainLen: len(ch.Values),
				ExportedLen: exported, Alert: ch.Alert, AckedMissing: missing}))
		}
	}
	return obs, errors.Join(errs...)
}

// opsOf returns the recorded operations of a workload (a copy).
func (r *Recorder) opsOf(workload string) []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Record
	for _, o := range r.ops {
		if o.Workload == workload {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
