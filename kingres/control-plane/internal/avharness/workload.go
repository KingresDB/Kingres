// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"
)

// Config of a workload run. Zero values get the defaults noted.
type Config struct {
	Writers int           // client processes that write (default 4)
	Readers int           // client processes that read across groups (default 4)
	Run     time.Duration // how long clients start new operations (default 10 s)

	// WriteInterval and ReadInterval are the pause between two operations of one client (0: back to back).
	WriteInterval, ReadInterval time.Duration

	// A transaction touches MinParts..MaxParts distinct groups (default 2..3, capped by the number of groups) with
	// RowsPerPart rows in each (default 1).
	MinParts, MaxParts, RowsPerPart int

	// RetireEvery: after this many writes a writer deletes (in one distributed transaction) an acknowledged
	// transaction of its own that is older than RetireAge writes of the whole run. 0 switches deletes off.
	RetireEvery int
	RetireAge   int64 // default 200

	// Statement shapes drawn from at random; empty means every shape the store supports.
	ReadShapes, WriteShapes []string
	// ReadWindow is the width of window reads in transaction values (default 300); KeysTxs the number of
	// transactions a keys read asks for (default 6).
	ReadWindow int64
	KeysTxs    int

	OpTimeout time.Duration // per operation (default 30 s)
	Seed      int64
}

func (c *Config) defaults(s Store) {
	if c.Writers == 0 {
		c.Writers = 4
	}
	if c.Readers == 0 {
		c.Readers = 4
	}
	if c.Run == 0 {
		c.Run = 10 * time.Second
	}
	if c.MinParts == 0 {
		c.MinParts = 2
	}
	if c.MaxParts < c.MinParts {
		c.MaxParts = c.MinParts
		if c.MaxParts < 3 {
			c.MaxParts = 3
		}
	}
	if c.RowsPerPart == 0 {
		c.RowsPerPart = 1
	}
	if c.RetireAge == 0 {
		c.RetireAge = 200
	}
	if len(c.ReadShapes) == 0 {
		c.ReadShapes = s.ReadShapes()
	}
	if len(c.WriteShapes) == 0 {
		c.WriteShapes = s.WriteShapes()
	}
	if c.ReadWindow == 0 {
		c.ReadWindow = 300
	}
	if c.KeysTxs == 0 {
		c.KeysTxs = 6
	}
	if c.OpTimeout == 0 {
		c.OpTimeout = 30 * time.Second
	}
}

// Summary counts what a run did (the checker's Stats say more; this is available without checking).
type Summary struct {
	Writes, WritesOK, WritesFail, WritesInfo int64
	Retires, RetiresOK                       int64
	Reads, ReadsOK                           int64
	KeyErrors                                int64
}

type issued struct {
	tx   int64
	rows []Row
	ok   bool
}

type runner struct {
	cfg    Config
	store  Store
	layout *Layout
	rec    *Recorder
	nextTx atomic.Int64
	sum    Summary

	mu      sync.Mutex
	recent  []*issued // the last transactions invoked, in order
	retired map[int64]bool
}

const recentMax = 4000

// Run starts the clients, lets them work for cfg.Run (or until ctx ends), waits for the operations in flight, and
// returns. The events go to rec; the caller then runs Final and Check. A nemesis runs beside it, in the caller's goroutine.
func Run(ctx context.Context, store Store, layout *Layout, rec *Recorder, cfg Config) (Summary, error) {
	cfg.defaults(store)
	if len(layout.Groups()) < 2 {
		return Summary{}, fmt.Errorf("avharness: %d group(s) with keys; a transaction needs at least two groups to be distributed", len(layout.Groups()))
	}
	r := &runner{cfg: cfg, store: store, layout: layout, rec: rec, retired: map[int64]bool{}}
	rctx, cancel := context.WithTimeout(ctx, cfg.Run)
	defer cancel()
	var wg sync.WaitGroup
	for p := 0; p < cfg.Writers; p++ {
		wg.Add(1)
		go func(p int) { defer wg.Done(); r.writer(rctx, p) }(p)
	}
	for i := 0; i < cfg.Readers; i++ {
		wg.Add(1)
		go func(p int) { defer wg.Done(); r.reader(rctx, p) }(cfg.Writers + i)
	}
	wg.Wait()
	return Summary{
		Writes: atomic.LoadInt64(&r.sum.Writes), WritesOK: atomic.LoadInt64(&r.sum.WritesOK), WritesFail: atomic.LoadInt64(&r.sum.WritesFail),
		WritesInfo: atomic.LoadInt64(&r.sum.WritesInfo), Retires: atomic.LoadInt64(&r.sum.Retires), RetiresOK: atomic.LoadInt64(&r.sum.RetiresOK),
		Reads: atomic.LoadInt64(&r.sum.Reads), ReadsOK: atomic.LoadInt64(&r.sum.ReadsOK), KeyErrors: atomic.LoadInt64(&r.sum.KeyErrors),
	}, nil
}

func (r *runner) via(p int) int {
	if n := r.store.Entries(); n > 0 {
		return p % n
	}
	return 0
}

func sleepOrDone(ctx context.Context, d time.Duration, rng *rand.Rand) {
	if d <= 0 {
		return
	}
	d = d/2 + time.Duration(rng.Int63n(int64(d)))
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (r *runner) writer(ctx context.Context, p int) {
	rng := rand.New(rand.NewSource(r.cfg.Seed + int64(p)*7919)) //nolint:gosec // workload randomness
	for n := 1; ctx.Err() == nil; n++ {
		if r.cfg.RetireEvery > 0 && n%r.cfg.RetireEvery == 0 {
			if it := r.pickRetire(rng); it != nil {
				r.retire(p, it, rng)
				sleepOrDone(ctx, r.cfg.WriteInterval, rng)
				continue
			}
		}
		r.write(p, rng)
		sleepOrDone(ctx, r.cfg.WriteInterval, rng)
	}
}

func (r *runner) opCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), r.cfg.OpTimeout)
}

func (r *runner) write(p int, rng *rand.Rand) {
	groups := r.layout.Groups()
	parts := r.cfg.MinParts
	max := r.cfg.MaxParts
	if max > len(groups) {
		max = len(groups)
	}
	if parts > max {
		parts = max
	}
	if max > parts {
		parts += rng.Intn(max - parts + 1)
	}
	var rows []Row
	for _, i := range rng.Perm(len(groups))[:parts] {
		for j := 0; j < r.cfg.RowsPerPart; j++ {
			k, err := r.layout.Take(groups[i])
			if err != nil {
				atomic.AddInt64(&r.sum.KeyErrors, 1)
				return
			}
			rows = append(rows, Row{K: k, G: groups[i]})
		}
	}
	shape := r.cfg.WriteShapes[rng.Intn(len(r.cfg.WriteShapes))]
	tx := r.nextTx.Add(1)
	it := &issued{tx: tx, rows: rows}
	r.mu.Lock()
	r.recent = append(r.recent, it)
	if len(r.recent) > recentMax {
		r.recent = r.recent[len(r.recent)-recentMax/2:]
	}
	r.mu.Unlock()
	atomic.AddInt64(&r.sum.Writes, 1)
	via := r.via(p)
	r.rec.Add(Event{Process: p, Type: Invoke, F: FWrite, Tx: tx, Rows: rows, Shape: shape, Via: via})
	ctx, cancel := r.opCtx()
	err := r.store.Write(ctx, p, WriteSpec{Tx: tx, Rows: rows, Shape: shape})
	cancel()
	switch {
	case err == nil:
		atomic.AddInt64(&r.sum.WritesOK, 1)
		r.mu.Lock()
		it.ok = true
		r.mu.Unlock()
		r.rec.Add(Event{Process: p, Type: OK, F: FWrite, Tx: tx, Via: via})
	case IsDefinite(err):
		atomic.AddInt64(&r.sum.WritesFail, 1)
		r.rec.Add(Event{Process: p, Type: Fail, F: FWrite, Tx: tx, Via: via, Err: err.Error()})
	default:
		atomic.AddInt64(&r.sum.WritesInfo, 1)
		r.rec.Add(Event{Process: p, Type: Info, F: FWrite, Tx: tx, Via: via, Err: err.Error()})
	}
}

// pickRetire takes an acknowledged, old, not yet retired transaction.
func (r *runner) pickRetire(rng *rand.Rand) *issued {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.nextTx.Load()
	var cands []*issued
	for _, it := range r.recent {
		if it.ok && !r.retired[it.tx] && cur-it.tx > r.cfg.RetireAge {
			cands = append(cands, it)
		}
	}
	if len(cands) == 0 {
		return nil
	}
	it := cands[rng.Intn(len(cands))]
	r.retired[it.tx] = true
	return it
}

func (r *runner) retire(p int, it *issued, rng *rand.Rand) {
	atomic.AddInt64(&r.sum.Retires, 1)
	via := r.via(p)
	r.rec.Add(Event{Process: p, Type: Invoke, F: FRetire, Tx: it.tx, Rows: it.rows, Via: via})
	ctx, cancel := r.opCtx()
	err := r.store.Write(ctx, p, WriteSpec{Tx: it.tx, Rows: it.rows, Retire: true, Shape: WriteMultiRow})
	cancel()
	switch {
	case err == nil:
		atomic.AddInt64(&r.sum.RetiresOK, 1)
		r.rec.Add(Event{Process: p, Type: OK, F: FRetire, Tx: it.tx, Via: via})
	case IsDefinite(err):
		r.rec.Add(Event{Process: p, Type: Fail, F: FRetire, Tx: it.tx, Via: via, Err: err.Error()})
	default:
		r.rec.Add(Event{Process: p, Type: Info, F: FRetire, Tx: it.tx, Via: via, Err: err.Error()})
	}
	_ = rng
}

func (r *runner) reader(ctx context.Context, p int) {
	rng := rand.New(rand.NewSource(r.cfg.Seed + int64(p)*104729)) //nolint:gosec // workload randomness
	for ctx.Err() == nil {
		r.read(p, rng)
		sleepOrDone(ctx, r.cfg.ReadInterval, rng)
	}
}

func (r *runner) read(p int, rng *rand.Rand) {
	shape := r.cfg.ReadShapes[rng.Intn(len(r.cfg.ReadShapes))]
	spec := ReadSpec{Shape: shape}
	ev := Event{Process: p, Type: Invoke, F: FRead, Shape: shape, Via: r.via(p)}
	if shape == ShapeKeys {
		r.mu.Lock()
		n := len(r.recent)
		for i := 0; i < r.cfg.KeysTxs && n > 0; i++ {
			// the newest transactions are the ones in flight
			it := r.recent[n-1-rng.Intn(minInt(n, 40))]
			spec.Txs = append(spec.Txs, it.tx)
			for _, row := range it.rows {
				spec.Keys = append(spec.Keys, row.K)
			}
		}
		r.mu.Unlock()
		if len(spec.Txs) == 0 { // nothing written yet
			spec.Shape, ev.Shape = ShapeWindow, ShapeWindow
			spec.Lo, ev.Lo = 1, 1
		} else {
			ev.Txs = dedup(spec.Txs)
		}
	} else {
		spec.Lo = r.nextTx.Load() - r.cfg.ReadWindow
		if spec.Lo < 1 {
			spec.Lo = 1
		}
		ev.Lo = spec.Lo
	}
	atomic.AddInt64(&r.sum.Reads, 1)
	r.rec.Add(ev)
	ctx, cancel := r.opCtx()
	seen, err := r.store.Read(ctx, p, spec)
	cancel()
	if err != nil {
		r.rec.Add(Event{Process: p, Type: Fail, F: FRead, Via: ev.Via, Err: err.Error()})
		return
	}
	atomic.AddInt64(&r.sum.ReadsOK, 1)
	r.rec.Add(Event{Process: p, Type: OK, F: FRead, Via: ev.Via, Seen: seen})
}

func dedup(in []int64) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Final reads the whole table with process number process, retrying until it succeeds or the time is up. Call it
// after the nemesis healed everything and recovery had time (see Cluster.Quiesce).
func Final(ctx context.Context, store Store, rec *Recorder, process int, within time.Duration) error {
	deadline := time.Now().Add(within)
	var last error
	for time.Now().Before(deadline) {
		rec.Add(Event{Process: process, Type: Invoke, F: FFinalRead})
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		seen, err := store.FinalRead(cctx)
		cancel()
		if err == nil {
			rec.Add(Event{Process: process, Type: OK, F: FFinalRead, Seen: seen})
			return nil
		}
		last = err
		rec.Add(Event{Process: process, Type: Fail, F: FFinalRead, Err: err.Error()})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("avharness: the final read did not succeed within %s: %w", within, last)
}
