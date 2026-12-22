// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// DefaultConfig is the shape of the workloads of the test plan: 1 to 4 operations per transaction spread over the groups, a share of single-group
// transactions, all four kinds of workload, observers.
func DefaultConfig() Config {
	return Config{
		Seed: 1, Workers: 12, Duration: 60 * time.Second,
		ListKeys: 24, RegKeys: 16, PredKeys: 24, Pairs: 12,
		CrossShare: 0.5, ListWeight: 4, RegWeight: 2, PredWeight: 3, ObserverShare: 0.2, BankShare: 0.2,
		PairRounds: 60, PairWorkers: 2,
		Hint: "auto", StmtTimeout: 30 * time.Second,
		Log: func(string, ...any) {},
	}
}

// Report is the outcome of one run.
type Report struct {
	Seed    int64
	Mode    string // the value of the setting during the run
	Hint    bool
	Elapsed time.Duration

	Check *Result
	Stats *Stats

	PairRounds      int
	PairBothCommit  int // the anomaly of issue 54: both transactions of a round zeroed their wallet and committed
	PairOneCommit   int
	PairNoneCommit  int
	PairFinalBroken int // rounds whose final state has both wallets at zero
	BankFinalBroken int
	History         *History
}

// Anomalies counts everything the run found.
func (r *Report) Anomalies() int {
	return len(r.Check.Cycles) + len(r.Check.Findings) + r.PairBothCommit + r.PairFinalBroken + r.BankFinalBroken + len(r.Stats.Invariant)
}

// Text renders the report.
func (r *Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "seed %d, setting kingres_shard.serializable_across_groups = %s, hint %v, %s\n", r.Seed, r.Mode, r.Hint, r.Elapsed.Round(time.Millisecond))
	b.WriteString(r.Check.Summary())
	fmt.Fprintf(&b, "attempts: %d; committed cross-group %d, single-group %d; aborted cross-group %d, single-group %d\n",
		r.Stats.Attempts, r.Stats.Cross.Committed, r.Stats.Single.Committed, r.Stats.Cross.Aborted, r.Stats.Single.Aborted)
	if len(r.Stats.Causes) > 0 {
		var ks []string
		for c := range r.Stats.Causes {
			ks = append(ks, string(c))
		}
		sort.Strings(ks)
		b.WriteString("aborts by cause:")
		for _, k := range ks {
			fmt.Fprintf(&b, " %s=%d", k, r.Stats.Causes[Cause(k)])
		}
		b.WriteString("\n")
	}
	if r.PairRounds > 0 {
		fmt.Fprintf(&b, "issue-54 game: %d rounds; both transactions committed (write skew) in %d, exactly one in %d, none in %d; final state with both wallets zero: %d\n",
			r.PairRounds, r.PairBothCommit, r.PairOneCommit, r.PairNoneCommit, r.PairFinalBroken)
	}
	fmt.Fprintf(&b, "bank guard: pairs with a negative sum in the final state: %d; negative sums seen by observers: %d\n", r.BankFinalBroken, len(r.Stats.Invariant))
	n := len(r.Check.Findings)
	if n > 0 {
		b.WriteString("findings:\n")
		for i, f := range r.Check.Findings {
			if i >= 10 {
				fmt.Fprintf(&b, "  ... and %d more\n", n-10)
				break
			}
			fmt.Fprintf(&b, "  %s\n", f)
		}
	}
	shown := map[Class]bool{}
	for i, c := range r.Check.Cycles {
		if shown[c.Class] {
			continue
		}
		shown[c.Class] = true
		fmt.Fprintf(&b, "%s\n", r.Check.CycleText[i])
	}
	if r.Anomalies() == 0 {
		b.WriteString("VERDICT: clean (no cycle, no finding, no violated invariant)\n")
	} else {
		fmt.Fprintf(&b, "VERDICT: ANOMALIES (%d cycles, %d findings, %d issue-54 rounds, %d bank violations)\n",
			len(r.Check.Cycles), len(r.Check.Findings), r.PairBothCommit+r.PairFinalBroken, r.BankFinalBroken+len(r.Stats.Invariant))
	}
	return b.String()
}

// Run runs the workloads against the cluster, waits for it to be quiet, reads the final state and checks the history.
func Run(ctx context.Context, cfg Config) (*Report, error) {
	if cfg.Log == nil {
		cfg.Log = func(string, ...any) {}
	}
	cl := &Cluster{DSNs: cfg.DSNs}
	env := &Env{Cfg: cfg, Cluster: cl}
	rep := &Report{Seed: cfg.Seed}
	valueCounter = 0

	if cfg.SetMode != "" {
		for i := range cfg.DSNs {
			if err := execOn(ctx, cfg.DSNs[i], fmt.Sprintf(`ALTER DATABASE postgres SET kingres_shard.serializable_across_groups = '%s'`, cfg.SetMode)); err != nil {
				return nil, fmt.Errorf("set mode on node %d: %w", i+1, err)
			}
		}
	}
	mode, err := queryOne(ctx, cfg.DSNs[0], `SHOW kingres_shard.serializable_across_groups`)
	if err != nil {
		return nil, err
	}
	rep.Mode = mode
	hintOK := false
	if _, err := queryOne(ctx, cfg.DSNs[0], `SHOW kingres_shard.cross_group`); err == nil {
		hintOK = true
	}
	switch cfg.Hint {
	case "auto":
		rep.Hint = hintOK
	case "on", "all":
		rep.Hint = true
		if !hintOK {
			return nil, fmt.Errorf("the hint was asked for, but this build has no kingres_shard.cross_group")
		}
	default:
		rep.Hint = false
	}
	if err := cl.Setup(ctx, cfg); err != nil {
		return nil, err
	}
	cfg.Log("setup done: %d groups", len(cl.groups))

	var hmu sync.Mutex
	var txns []*Txn
	record := func(t *Txn) {
		if t == nil {
			return
		}
		hmu.Lock()
		txns = append(txns, t)
		hmu.Unlock()
	}
	st := &Stats{}
	runCtx, cancel := context.WithTimeout(ctx, cfg.Duration)
	defer cancel()
	start := time.Now()

	if cfg.Nemesis != nil {
		if err := cfg.Nemesis.Start(runCtx, env); err != nil {
			return nil, err
		}
	}
	var wg sync.WaitGroup
	var idMu sync.Mutex
	nextID := 0
	newID := func() int { idMu.Lock(); defer idMu.Unlock(); nextID++; return nextID }
	done := func() bool {
		cr, sg := st.counts()
		if cfg.CrossTarget == 0 && cfg.SingleTarget == 0 {
			return false // the duration ends the run
		}
		return (cfg.CrossTarget == 0 || cr >= cfg.CrossTarget) && (cfg.SingleTarget == 0 || sg >= cfg.SingleTarget)
	}
	useHint := func(crossDeliberate bool) bool {
		switch cfg.Hint {
		case "all":
			return true
		case "on":
			return crossDeliberate
		case "auto":
			return hintOK && crossDeliberate
		}
		return false
	}
	workers := make([]*worker, cfg.Workers+2*cfg.PairWorkers)
	for i := range workers {
		workers[i] = &worker{id: i, cfg: cfg, cl: cl, rng: rand.New(rand.NewSource(cfg.Seed*1000003 + int64(i))), node: i % len(cfg.DSNs), hintOK: hintOK}
	}
	for i := 0; i < cfg.Workers; i++ {
		wk := workers[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			for runCtx.Err() == nil && !done() {
				if cfg.Nemesis != nil {
					// a fault set up for the next transaction of this session (for example a fault point that kills the origin)
					if sql := cfg.Nemesis.SessionInit(wk.id, wk.rng); sql != "" {
						if wk.ensureConn(runCtx) == nil {
							_, _ = wk.exec(runCtx, sql)
						}
					}
				}
				if wk.rng.Float64() < cfg.BankShare && cfg.Pairs > 0 {
					record(wk.bankTxn(runCtx, st, newID()))
					continue
				}
				cross := wk.rng.Float64() < cfg.CrossShare
				observer := cross && wk.rng.Float64() < cfg.ObserverShare
				ops := wk.plan(cross, observer)
				record(wk.runOne(runCtx, newID(), cross, observer, ops, st, useHint(cross), ""))
			}
		}()
	}
	// the issue-54 game
	rounds := make(chan int, cfg.PairRounds)
	for r := 0; r < cfg.PairRounds; r++ {
		rounds <- r
	}
	close(rounds)
	var pmu sync.Mutex
	var pres []pairResult
	for i := 0; i < cfg.PairWorkers; i++ {
		a, b := workers[cfg.Workers+2*i], workers[cfg.Workers+2*i+1]
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range rounds {
				if runCtx.Err() != nil {
					return
				}
				res := a.pairRound(runCtx, r, b, useHint(true))
				pmu.Lock()
				pres = append(pres, res)
				pmu.Unlock()
			}
		}()
	}
	// moves under load
	if cfg.MoveEvery > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mrng := rand.New(rand.NewSource(cfg.Seed + 77))
			for runCtx.Err() == nil {
				select {
				case <-runCtx.Done():
					return
				case <-time.After(cfg.MoveEvery):
				}
				if err := moveRandomBucket(runCtx, cl, cfg, mrng); err != nil {
					cfg.Log("move: %v", err)
				}
			}
		}()
	}
	// the run ends when the workers have finished
	wg.Wait()
	rep.Elapsed = time.Since(start)
	if cfg.Nemesis != nil {
		if err := cfg.Nemesis.Stop(env); err != nil {
			cfg.Log("nemesis stop: %v", err)
		}
	}
	cancel()

	// quiet: no prepared transaction left on any node
	if err := waitQuiet(ctx, cfg, 180*time.Second); err != nil {
		cfg.Log("quiet: %v (the checker counts the indeterminate transactions)", err)
	}
	h, err := finalState(ctx, cfg)
	if err != nil {
		return nil, err
	}
	h.GroupOf = cl.groupOf
	h.Txns = txns
	for i, t := range h.Txns {
		t.ID = i + 1 // keep the ids unique and in the order recorded
	}
	rep.History = h
	rep.Check = Check(h)
	rep.Stats = st
	rep.PairRounds = len(pres)
	for _, r := range pres {
		switch {
		case r.aCommit && r.bCommit:
			rep.PairBothCommit++
		case r.aCommit || r.bCommit:
			rep.PairOneCommit++
		default:
			rep.PairNoneCommit++
		}
	}
	rep.PairFinalBroken, rep.BankFinalBroken, err = finalInvariants(ctx, cfg, cl)
	if err != nil {
		return nil, err
	}
	return rep, nil
}

func execOn(ctx context.Context, dsn, sql string) error {
	c, err := connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	_, err = c.Exec(ctx, sql)
	return err
}

func queryOne(ctx context.Context, dsn, sql string) (string, error) {
	c, err := connect(ctx, dsn)
	if err != nil {
		return "", err
	}
	defer c.Close(ctx)
	var s string
	err = c.QueryRow(ctx, sql).Scan(&s)
	return s, err
}

func waitQuiet(ctx context.Context, cfg Config, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		total := 0
		for _, dsn := range cfg.DSNs {
			s, err := queryOne(ctx, dsn, `SELECT count(*) FROM pg_prepared_xacts`)
			if err != nil {
				total++ // a node that does not answer is not quiet
				continue
			}
			var n int
			fmt.Sscan(s, &n)
			total += n
		}
		if total == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d prepared transaction(s) or unreachable node(s) after %s", total, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func finalState(ctx context.Context, cfg Config) (*History, error) {
	h := &History{FinalList: map[int][]int64{}, FinalReg: map[int]int64{}, FinalPred: map[int][]int64{}}
	db, err := connect(ctx, cfg.DSNs[0])
	if err != nil {
		return nil, err
	}
	defer db.Close(ctx)
	rows, err := db.Query(ctx, `SELECT id, l FROM public.xg_list`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int
		var l []int64
		if err := rows.Scan(&id, &l); err != nil {
			return nil, err
		}
		h.FinalList[id] = l
	}
	rows.Close()
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	rows, err = db.Query(ctx, `SELECT id, v FROM public.xg_reg`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int
		var v int64
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		h.FinalReg[id] = v
	}
	rows.Close()
	rows, err = db.Query(ctx, `SELECT k, v FROM public.xg_pred ORDER BY k, v`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k int
		var v int64
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		h.FinalPred[k] = append(h.FinalPred[k], v)
	}
	rows.Close()
	return h, rows.Err()
}

func finalInvariants(ctx context.Context, cfg Config, cl *Cluster) (pairs, bank int, err error) {
	db, err := connect(ctx, cfg.DSNs[0])
	if err != nil {
		return 0, 0, err
	}
	defer db.Close(ctx)
	bal := map[int]int64{}
	rows, err := db.Query(ctx, `SELECT id, bal FROM public.xg_pair`)
	if err != nil {
		return 0, 0, err
	}
	for rows.Next() {
		var id int
		var b int64
		if err := rows.Scan(&id, &b); err != nil {
			return 0, 0, err
		}
		bal[id] = b
	}
	rows.Close()
	for _, p := range cl.gameIDs {
		if bal[p[0]] == 0 && bal[p[1]] == 0 {
			pairs++
		}
	}
	for i := 0; i < cfg.Pairs; i++ {
		if bal[2*i]+bal[2*i+1] < 0 {
			bank++
		}
	}
	return pairs, bank, nil
}

// moveRandomBucket moves one bucket of the colocation group of the tables to another group, through the public SQL function.
func moveRandomBucket(ctx context.Context, cl *Cluster, cfg Config, rng *rand.Rand) error {
	db, err := connect(ctx, cfg.DSNs[0])
	if err != nil {
		return err
	}
	defer db.Close(ctx)
	var col, bucket, from int
	if err := db.QueryRow(ctx, `SELECT m.colocation_id, m.bucket, m.group_id FROM kingres.bucket_map m
		WHERE m.colocation_id = (SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.xg_list'::regclass) AND m.state = 'active' ORDER BY random() LIMIT 1`).Scan(&col, &bucket, &from); err != nil {
		return err
	}
	cl.mu.RLock()
	groups := append([]int(nil), cl.groups...)
	cl.mu.RUnlock()
	to := from
	for to == from {
		to = groups[rng.Intn(len(groups))]
	}
	c, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	if _, err := db.Exec(c, `SELECT kingres.move_bucket($1, $2, $3)`, col, bucket, to); err != nil {
		return err
	}
	return cl.RefreshGroups(ctx, cfg)
}

var _ = pgx.ErrNoRows
