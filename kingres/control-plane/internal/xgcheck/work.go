// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Config is one run of the workloads against a cluster.
type Config struct {
	DSNs []string // one per node; a worker's session starts on node (worker mod len)
	Seed int64

	Workers int
	// The run ends when every non-zero target is reached or the duration ends.
	CrossTarget  int
	SingleTarget int
	Duration     time.Duration

	ListKeys, RegKeys, PredKeys int
	Pairs                       int // pairs of accounts for the bank-guard workload
	// CrossShare is the share of the generated transactions that are deliberately cross-group (0 to 1).
	CrossShare float64
	// Weights of the micro-operation kinds inside a transaction.
	ListWeight, RegWeight, PredWeight int
	ObserverShare                     float64 // share of the cross-group transactions that are read-only observers
	BankShare                         float64 // share of the transactions that are bank-guard withdrawals, deposits or observers
	PairRounds                        int     // rounds of the issue-54 game (two overlapping transactions each), run by PairWorkers
	PairWorkers                       int
	// Hint: "off", "on" (SET LOCAL kingres_shard.cross_group = on as the first statement of a deliberately cross-group transaction), "all", or "auto".
	Hint string
	// "mixed": each deliberately cross-group transaction is hinted with probability one half, and the issue-54 game and the bank guard alternate (the late and the fresh gate meet on the same keys).
	// SetMode, when not empty, is set as ALTER DATABASE ... SET kingres_shard.serializable_across_groups on every node before the run.
	SetMode string
	// StmtTimeout bounds one statement; a timeout is not a verdict on the transaction (see classify).
	StmtTimeout time.Duration
	// The bound of the run (test plan T6): a run is complete only when it committed at least MinCross cross-group and MinSingle single-group transactions, at most
	// MaxIndetShare of all attempted transactions stayed indeterminate, and every node reported ExpectMode (when not empty) as the mode in effect.
	MinCross, MinSingle int
	MaxIndetShare       float64
	ExpectMode          string
	NoBound             bool // development runs: do not require a bound
	// Plain runs against one plain PostgreSQL server without the extension (test plan T2): ordinary tables, one group, no hint, no cross-group traffic.
	Plain bool
	// LongHolders is the number of sessions that keep a serializable transaction open for a few seconds again and again, so that committed
	// transactions are retained and the SSI structures of the server fill up (with low max_pred_locks_* settings: summarisation).
	LongHolders int
	// MoveEvery, when not zero, moves a random bucket to another group at this interval during the run (a cut-over under load, test plan T5).
	MoveEvery time.Duration
	// Faults, when not nil, is called once a second during the run with the elapsed time (the nemesis of T4).
	Nemesis Nemesis
	Log     func(format string, args ...any)
}

// Nemesis is what a fault schedule has to offer the run (T4). The implementation lives in nemesis.go and refuses to act without the owner's go-ahead.
type Nemesis interface {
	// Start is called once the data is loaded; Stop when the workers have stopped. Both may block.
	Start(ctx context.Context, env *Env) error
	Stop(env *Env) error
	// SessionInit returns SQL to run on a worker session before one transaction (a fault point set for that transaction), or "".
	SessionInit(worker int, rng *rand.Rand) string
}

// Env is what a nemesis and a run share.
type Env struct {
	Cfg     Config
	Cluster *Cluster
}

// Cluster is the connection side of the cluster under test.
type Cluster struct {
	DSNs []string
	// group maps for the keys of the three tables, refreshed after a move
	mu        sync.RWMutex
	listGroup []int
	regGroup  []int
	predGroup []int
	pairGroup [][2]int
	gameIDs   [][2]int
	groups    []int // the shard groups that exist
}

func (c *Cluster) groupOf(t Table, k int) int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	switch t {
	case TList:
		return c.listGroup[k]
	case TReg:
		return c.regGroup[k]
	default:
		return c.predGroup[k]
	}
}

func connect(ctx context.Context, dsn string) (*pgx.Conn, error) {
	cc, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cc.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cc.ConnectTimeout = 10 * time.Second
	return pgx.ConnectConfig(ctx, cc)
}

// Setup creates the tables and loads the keys. The cluster must be empty of them.
func (c *Cluster) Setup(ctx context.Context, cfg Config) error {
	db, err := connect(ctx, c.DSNs[0])
	if err != nil {
		return err
	}
	defer db.Close(ctx)
	stmts := []string{
		`CREATE TABLE public.xg_list (id int PRIMARY KEY, l bigint[] NOT NULL DEFAULT '{}')`,
		`SELECT kingres.create_distributed_table('public.xg_list', 'id', bucket_count => 48)`,
		`CREATE TABLE public.xg_reg (id int PRIMARY KEY, v bigint NOT NULL DEFAULT 0)`,
		`SELECT kingres.create_distributed_table('public.xg_reg', 'id', bucket_count => 48)`,
		`CREATE TABLE public.xg_pred (k int NOT NULL, v bigint NOT NULL, PRIMARY KEY (k, v))`,
		`SELECT kingres.create_distributed_table('public.xg_pred', 'k', bucket_count => 48)`,
		`CREATE TABLE public.xg_pair (id int PRIMARY KEY, bal bigint NOT NULL)`,
		`SELECT kingres.create_distributed_table('public.xg_pair', 'id', bucket_count => 48)`,
		fmt.Sprintf(`INSERT INTO public.xg_list SELECT g FROM generate_series(0, %d) g`, cfg.ListKeys-1),
		fmt.Sprintf(`INSERT INTO public.xg_reg SELECT g, 0 FROM generate_series(0, %d) g`, cfg.RegKeys-1),
		// pairs of accounts: the ids 2*i and 2*i+1 are the two wallets of pair i
		fmt.Sprintf(`INSERT INTO public.xg_pair SELECT g, 100 FROM generate_series(0, %d) g`, 2*cfg.Pairs-1),
		`GRANT ALL ON public.xg_list, public.xg_reg, public.xg_pred, public.xg_pair TO PUBLIC`,
	}
	for _, s := range stmts {
		if cfg.Plain && strings.Contains(s, "create_distributed_table") {
			continue
		}
		if _, err := db.Exec(ctx, s); err != nil {
			return fmt.Errorf("setup %q: %w", firstWords(s), err)
		}
	}
	// the issue-54 game: two wallets of 1000 on two different groups for every round
	if cfg.PairRounds > 0 && cfg.Plain {
		const base = 1000000
		c.gameIDs = nil
		for r := 0; r < cfg.PairRounds; r++ {
			p := [2]int{base + 2*r, base + 2*r + 1}
			c.gameIDs = append(c.gameIDs, p)
			if _, err := db.Exec(ctx, `INSERT INTO public.xg_pair VALUES ($1, 1000), ($2, 1000)`, p[0], p[1]); err != nil {
				return err
			}
		}
	} else if cfg.PairRounds > 0 {
		const base = 1000000
		gs, err := groupsOfRange(ctx, db, "xg_pair", base, base+6*cfg.PairRounds+60)
		if err != nil {
			return err
		}
		c.gameIDs = nil
		var held []int // ids whose partner is not found yet
		for id := base; id <= base+6*cfg.PairRounds+60 && len(c.gameIDs) < cfg.PairRounds; id++ {
			matched := false
			for i, h := range held {
				if gs[h] != gs[id] {
					c.gameIDs = append(c.gameIDs, [2]int{h, id})
					held = append(held[:i], held[i+1:]...)
					matched = true
					break
				}
			}
			if !matched {
				held = append(held, id)
			}
		}
		if len(c.gameIDs) < cfg.PairRounds {
			return fmt.Errorf("found only %d pairs of wallets on two groups", len(c.gameIDs))
		}
		for _, p := range c.gameIDs {
			if _, err := db.Exec(ctx, `INSERT INTO public.xg_pair VALUES ($1, 1000), ($2, 1000)`, p[0], p[1]); err != nil {
				return err
			}
		}
	}
	return c.RefreshGroups(ctx, cfg)
}

// groupsOfRange returns the shard group of every id of a table in [lo, hi].
func groupsOfRange(ctx context.Context, db *pgx.Conn, tbl string, lo, hi int) (map[int]int, error) {
	rows, err := db.Query(ctx, fmt.Sprintf(`SELECT k, (SELECT m.group_id FROM kingres.bucket_map m WHERE m.colocation_id = x.c AND m.bucket = kingres.bucket_for(x.c, k))
		FROM generate_series(%d, %d) k, (SELECT colocation_id c FROM kingres.dist_table WHERE relid = 'public.%s'::regclass) x`, lo, hi, tbl))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]int{}
	for rows.Next() {
		var k, g int
		if err := rows.Scan(&k, &g); err != nil {
			return nil, err
		}
		out[k] = g
	}
	return out, rows.Err()
}

func firstWords(s string) string {
	if len(s) > 60 {
		return s[:60]
	}
	return s
}

// RefreshGroups reads which group owns every key of every table.
func (c *Cluster) RefreshGroups(ctx context.Context, cfg Config) error {
	if cfg.Plain {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.listGroup, c.regGroup, c.predGroup = make([]int, cfg.ListKeys), make([]int, cfg.RegKeys), make([]int, cfg.PredKeys+1)
		c.pairGroup = nil
		for i := 0; i < cfg.Pairs; i++ {
			c.pairGroup = append(c.pairGroup, [2]int{0, 0})
		}
		c.groups = []int{0}
		return nil
	}
	db, err := connect(ctx, c.DSNs[0])
	if err != nil {
		return err
	}
	defer db.Close(ctx)
	read := func(tbl string, n int) ([]int, error) {
		out := make([]int, n)
		rows, err := db.Query(ctx, fmt.Sprintf(`SELECT k, (SELECT m.group_id FROM kingres.bucket_map m WHERE m.colocation_id = x.c AND m.bucket = kingres.bucket_for(x.c, k))
			FROM generate_series(0, %d) k, (SELECT colocation_id c FROM kingres.dist_table WHERE relid = 'public.%s'::regclass) x`, n-1, tbl))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var k, g int
			if err := rows.Scan(&k, &g); err != nil {
				return nil, err
			}
			out[k] = g
		}
		return out, rows.Err()
	}
	l, err := read("xg_list", cfg.ListKeys)
	if err != nil {
		return err
	}
	r, err := read("xg_reg", cfg.RegKeys)
	if err != nil {
		return err
	}
	p, err := read("xg_pred", cfg.PredKeys+1)
	if err != nil {
		return err
	}
	pairs, err := read("xg_pair", 2*cfg.Pairs)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.listGroup, c.regGroup, c.predGroup = l, r, p
	c.pairGroup = nil
	for i := 0; i < cfg.Pairs; i++ {
		c.pairGroup = append(c.pairGroup, [2]int{pairs[2*i], pairs[2*i+1]})
	}
	seen := map[int]bool{}
	c.groups = nil
	for _, g := range l {
		if !seen[g] {
			seen[g] = true
			c.groups = append(c.groups, g)
		}
	}
	c.mu.Unlock()
	return nil
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// generation

type genOp struct {
	table Table
	kind  OpKind
	key   int
	lo    int
	hi    int
}

// worker state
type worker struct {
	id     int
	cfg    Config
	cl     *Cluster
	rng    *rand.Rand
	conn   *pgx.Conn
	node   int
	hintOK bool
}

func (w *worker) keysByGroup(t Table) map[int][]int {
	w.cl.mu.RLock()
	defer w.cl.mu.RUnlock()
	var src []int
	switch t {
	case TList:
		src = w.cl.listGroup
	case TReg:
		src = w.cl.regGroup
	default:
		src = w.cl.predGroup[:w.cfg.PredKeys]
	}
	m := map[int][]int{}
	for k, g := range src {
		m[g] = append(m[g], k)
	}
	return m
}

func (w *worker) pickTable() Table {
	tot := w.cfg.ListWeight + w.cfg.RegWeight + w.cfg.PredWeight
	if tot == 0 {
		return TList
	}
	x := w.rng.Intn(tot)
	switch {
	case x < w.cfg.ListWeight:
		return TList
	case x < w.cfg.ListWeight+w.cfg.RegWeight:
		return TReg
	}
	return TPred
}

// plan builds the operations of one transaction. cross asks for at least two groups, observer for read-only operations.
func (w *worker) plan(cross, observer bool) []genOp {
	n := 1 + w.rng.Intn(4)
	if cross && n < 2 {
		n = 2
	}
	w.cl.mu.RLock()
	groups := append([]int(nil), w.cl.groups...)
	w.cl.mu.RUnlock()
	g0 := groups[w.rng.Intn(len(groups))]
	var ops []genOp
	used := map[int]bool{}
	for i := 0; i < n; i++ {
		g := g0
		if cross {
			// alternate through random groups, and force the last operation onto a group not used yet if all were the same
			g = groups[w.rng.Intn(len(groups))]
			if i == n-1 && len(used) == 1 {
				for _, cand := range groups {
					if !used[cand] {
						g = cand
						break
					}
				}
			}
		}
		used[g] = true
		t := w.pickTable()
		ops = append(ops, w.oneOp(t, g, observer))
	}
	return ops
}

func (w *worker) oneOp(t Table, g int, observer bool) genOp {
	kb := w.keysByGroup(t)[g]
	if len(kb) == 0 { // a group without a key of this table: any key
		all := w.keysByGroup(t)
		for _, ks := range all {
			kb = ks
			break
		}
	}
	k := kb[w.rng.Intn(len(kb))]
	switch t {
	case TList:
		if observer || w.rng.Intn(2) == 0 {
			return genOp{table: TList, kind: OpRead, key: k}
		}
		return genOp{table: TList, kind: OpAppend, key: k}
	case TReg:
		if observer || w.rng.Intn(2) == 0 {
			return genOp{table: TReg, kind: OpRead, key: k}
		}
		return genOp{table: TReg, kind: OpWrite, key: k}
	}
	if observer || w.rng.Intn(2) == 0 {
		lo := k
		hi := lo + w.rng.Intn(3)
		if hi >= w.cfg.PredKeys {
			hi = w.cfg.PredKeys - 1
		}
		return genOp{table: TPred, kind: OpScan, lo: lo, hi: hi, key: k}
	}
	return genOp{table: TPred, kind: OpInsert, key: k}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// execution

// Cause names why an attempt failed, for the statistics of the retries (test plan T6 item 6).
type Cause string

// classify maps an error to its SQLSTATE and the cause of the design's table of errors.
func classify(err error) (state string, cause Cause) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		msg := pe.Message
		switch pe.Code {
		case "40001":
			switch {
			case strings.Contains(msg, "committed on group") || strings.Contains(msg, "after the snapshot") || strings.Contains(msg, "after this transaction took its snapshot"):
				return pe.Code, "late-check"
			case strings.Contains(msg, "is busy"):
				return pe.Code, "gate-busy"
			case strings.Contains(msg, "waited"):
				return pe.Code, "gate-timeout"
			case strings.Contains(msg, "rolled back savepoint"):
				return pe.Code, "doomed"
			case strings.Contains(msg, "idle"):
				return pe.Code, "idle"
			case strings.Contains(msg, "read/write dependencies"):
				return pe.Code, "ssi"
			case strings.Contains(msg, "concurrent update") || strings.Contains(msg, "concurrent delete"):
				return pe.Code, "ww"
			}
			return pe.Code, "40001-other"
		case "40P01":
			return pe.Code, "deadlock"
		case "0A000":
			return pe.Code, "refused"
		case "42501":
			return pe.Code, "no-privilege"
		case "55P03":
			return pe.Code, "lock-timeout"
		case "25006":
			return pe.Code, "read-only"
		}
		return pe.Code, Cause("error " + pe.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "", "timeout"
	}
	return "", "connection"
}

// definitelyAborted says whether an error at COMMIT tells that the transaction did not commit.
func definitelyAborted(state string) bool {
	switch state {
	case "40001", "40P01", "0A000", "42501", "55P03", "25006", "23505", "23503":
		return true
	}
	return false
}

// Stats counts what happened.
type Stats struct {
	mu                                      sync.Mutex
	Attempts                                int
	Causes                                  map[Cause]int
	ByState                                 map[string]int
	Cross                                   struct{ Committed, Aborted int }
	HintedCommitted, UnhintedCrossCommitted int
	Single                                  struct{ Committed, Aborted int }
	Invariant                               []string
}

func (s *Stats) add(t *Txn, cause Cause, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Attempts++
	if s.Causes == nil {
		s.Causes = map[Cause]int{}
		s.ByState = map[string]int{}
	}
	switch {
	case t.Status == Committed && t.Cross():
		s.Cross.Committed++
		if t.Hinted {
			s.HintedCommitted++
		} else {
			s.UnhintedCrossCommitted++
		}
	case t.Status == Committed:
		s.Single.Committed++
	case t.Cross():
		s.Cross.Aborted++
	default:
		s.Single.Aborted++
	}
	if t.Status != Committed {
		s.Causes[cause]++
		s.ByState[state]++
	}
}

func (s *Stats) violate(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Invariant) < 200 {
		s.Invariant = append(s.Invariant, fmt.Sprintf(format, args...))
	}
}

func (s *Stats) counts() (cross, single int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Cross.Committed, s.Single.Committed
}

var valueCounter int64

func nextValue() int64 { return atomic.AddInt64(&valueCounter, 1) }

func (w *worker) ensureConn(ctx context.Context) error {
	if w.conn != nil && !w.conn.IsClosed() {
		return nil
	}
	var err error
	for attempt := 0; attempt < 30; attempt++ {
		w.conn, err = connect(ctx, w.cfg.DSNs[w.node])
		if err == nil {
			if w.hintOK {
				return nil
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return err
}

func (w *worker) exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c, cancel := context.WithTimeout(ctx, w.cfg.StmtTimeout)
	defer cancel()
	return w.conn.Exec(c, sql, args...)
}

// runOne executes one generated transaction and returns its record. A nil record means the context ended.
func (w *worker) runOne(ctx context.Context, id int, cross, observer bool, ops []genOp, st *Stats, hint bool, preSQL string) *Txn {
	t := &Txn{ID: id, Process: w.id, Origin: w.node, Start: time.Now(), Hinted: hint}
	groupSet := map[int]bool{}
	for _, o := range ops {
		if o.kind == OpScan {
			for k := o.lo; k <= o.hi; k++ {
				groupSet[w.cl.groupOf(TPred, k)] = true
			}
			continue
		}
		groupSet[w.cl.groupOf(o.table, o.key)] = true
	}
	for g := range groupSet {
		t.Groups = append(t.Groups, g)
	}
	if err := w.ensureConn(ctx); err != nil {
		return nil
	}
	fail := func(err error) *Txn {
		state, cause := classify(err)
		t.Err = fmt.Sprintf("%s %v", state, err)
		t.Status = Aborted
		rb, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = w.conn.Exec(rb, "ROLLBACK")
		cancel()
		if cause == "connection" || cause == "timeout" {
			_ = w.conn.Close(context.Background())
		}
		t.End = time.Now()
		st.add(t, cause, state)
		return t
	}
	if preSQL != "" {
		if _, err := w.exec(ctx, preSQL); err != nil {
			return fail(err)
		}
	}
	if _, err := w.exec(ctx, "BEGIN ISOLATION LEVEL SERIALIZABLE"); err != nil {
		return fail(err)
	}
	if hint {
		if _, err := w.exec(ctx, "SET LOCAL kingres_shard.cross_group = on"); err != nil {
			return fail(err)
		}
	}
	for _, o := range ops {
		mo, err := w.doOp(ctx, o)
		if err != nil {
			return fail(err)
		}
		t.Ops = append(t.Ops, mo)
	}
	tag, err := w.exec(ctx, "COMMIT")
	if err == nil && !commitTag(tag) {
		err = errSilentRollback
	}
	t.End = time.Now()
	if err != nil {
		state, cause := classify(err)
		t.Err = fmt.Sprintf("%s %v", state, err)
		if definitelyAborted(state) {
			t.Status = Aborted
			rb, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = w.conn.Exec(rb, "ROLLBACK")
			cancel()
		} else {
			t.Status = Indeterminate
			_ = w.conn.Close(context.Background())
		}
		st.add(t, cause, state)
		return t
	}
	t.Status = Committed
	st.add(t, "", "")
	return t
}

func (w *worker) doOp(ctx context.Context, o genOp) (MicroOp, error) {
	c, cancel := context.WithTimeout(ctx, w.cfg.StmtTimeout)
	defer cancel()
	switch {
	case o.table == TList && o.kind == OpRead:
		var l []int64
		if err := w.conn.QueryRow(c, `SELECT l FROM public.xg_list WHERE id = $1`, o.key).Scan(&l); err != nil {
			return MicroOp{}, err
		}
		return MicroOp{Table: TList, Kind: OpRead, Key: o.key, Seen: l}, nil
	case o.table == TList && o.kind == OpAppend:
		v := nextValue()
		tag, err := w.conn.Exec(c, `UPDATE public.xg_list SET l = l || $1::bigint WHERE id = $2`, v, o.key)
		if err != nil {
			return MicroOp{}, err
		}
		if tag.RowsAffected() != 1 {
			return MicroOp{}, fmt.Errorf("append touched %d rows", tag.RowsAffected())
		}
		return MicroOp{Table: TList, Kind: OpAppend, Key: o.key, Val: v}, nil
	case o.table == TReg && o.kind == OpRead:
		var v int64
		if err := w.conn.QueryRow(c, `SELECT v FROM public.xg_reg WHERE id = $1`, o.key).Scan(&v); err != nil {
			return MicroOp{}, err
		}
		return MicroOp{Table: TReg, Kind: OpRead, Key: o.key, Val: v}, nil
	case o.table == TReg && o.kind == OpWrite:
		var prev int64
		if err := w.conn.QueryRow(c, `SELECT v FROM public.xg_reg WHERE id = $1`, o.key).Scan(&prev); err != nil {
			return MicroOp{}, err
		}
		v := nextValue()
		if _, err := w.conn.Exec(c, `UPDATE public.xg_reg SET v = $1 WHERE id = $2`, v, o.key); err != nil {
			return MicroOp{}, err
		}
		return MicroOp{Table: TReg, Kind: OpWrite, Key: o.key, Val: v, Prev: prev}, nil
	case o.table == TPred && o.kind == OpInsert:
		v := nextValue()
		if _, err := w.conn.Exec(c, `INSERT INTO public.xg_pred (k, v) VALUES ($1, $2)`, o.key, v); err != nil {
			return MicroOp{}, err
		}
		return MicroOp{Table: TPred, Kind: OpInsert, Key: o.key, Val: v}, nil
	default: // scan
		rows, err := w.conn.Query(c, `SELECT v FROM public.xg_pred WHERE k BETWEEN $1 AND $2`, o.lo, o.hi)
		if err != nil {
			return MicroOp{}, err
		}
		var seen []int64
		for rows.Next() {
			var v int64
			if err := rows.Scan(&v); err != nil {
				rows.Close()
				return MicroOp{}, err
			}
			seen = append(seen, v)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return MicroOp{}, err
		}
		return MicroOp{Table: TPred, Kind: OpScan, Lo: o.lo, Hi: o.hi, Seen: seen}, nil
	}
}

// bank: the guard over a pair of wallets. A withdrawal reads both wallets and takes amt from one of them when the pair would still hold at least 0;
// the sum of a pair can only become negative if two withdrawals from the two wallets both passed the guard on the same state (write skew).
func (w *worker) bankTxn(ctx context.Context, st *Stats, id int, hint bool) *Txn {
	t := &Txn{ID: id, Process: w.id, Origin: w.node, Start: time.Now(), Hinted: hint}
	if err := w.ensureConn(ctx); err != nil {
		return nil
	}
	w.cl.mu.RLock()
	pg := w.cl.pairGroup
	w.cl.mu.RUnlock()
	p := w.rng.Intn(len(pg))
	a, b := 2*p, 2*p+1
	set := map[int]bool{pg[p][0]: true, pg[p][1]: true}
	for g := range set {
		t.Groups = append(t.Groups, g)
	}
	amt := int64(10 + w.rng.Intn(60))
	kind := w.rng.Intn(6) // 0..3 withdraw, 4 deposit, 5 observe
	if kind == 4 && p%2 == 0 {
		kind = 5 // the even pairs never get a deposit: a write skew on them can not be healed before the final read
	}
	abort := func(err error) *Txn {
		state, cause := classify(err)
		t.Status, t.Err, t.End = Aborted, fmt.Sprintf("%s %v", state, err), time.Now()
		rb, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = w.conn.Exec(rb, "ROLLBACK")
		cancel()
		if cause == "connection" || cause == "timeout" {
			_ = w.conn.Close(context.Background())
		}
		st.add(t, cause, state)
		return t
	}
	if _, err := w.exec(ctx, "BEGIN ISOLATION LEVEL SERIALIZABLE"); err != nil {
		return abort(err)
	}
	if hint {
		if _, err := w.exec(ctx, "SET LOCAL kingres_shard.cross_group = on"); err != nil {
			return abort(err)
		}
	}
	c, cancel := context.WithTimeout(ctx, w.cfg.StmtTimeout)
	defer cancel()
	var ba, bb int64
	if err := w.conn.QueryRow(c, `SELECT bal FROM public.xg_pair WHERE id = $1`, a).Scan(&ba); err != nil {
		return abort(err)
	}
	if err := w.conn.QueryRow(c, `SELECT bal FROM public.xg_pair WHERE id = $1`, b).Scan(&bb); err != nil {
		return abort(err)
	}
	switch {
	case kind <= 3:
		if ba+bb-amt >= 0 {
			target := a
			if kind%2 == 1 {
				target = b
			}
			if _, err := w.conn.Exec(c, `UPDATE public.xg_pair SET bal = bal - $1 WHERE id = $2`, amt, target); err != nil {
				return abort(err)
			}
		}
	case kind == 4:
		if _, err := w.conn.Exec(c, `UPDATE public.xg_pair SET bal = bal + $1 WHERE id = $2`, amt, a); err != nil {
			return abort(err)
		}
	}
	tag, err := w.exec(ctx, "COMMIT")
	if err == nil && !commitTag(tag) {
		err = errSilentRollback
	}
	t.End = time.Now()
	if err != nil {
		state, cause := classify(err)
		t.Err = fmt.Sprintf("%s %v", state, err)
		if definitelyAborted(state) {
			t.Status = Aborted
			rb, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = w.conn.Exec(rb, "ROLLBACK")
			cancel2()
		} else {
			t.Status = Indeterminate
			_ = w.conn.Close(context.Background())
		}
		st.add(t, cause, state)
		return t
	}
	t.Status = Committed
	if ba+bb < 0 {
		// every committed bank transaction must have read a sum that a serial execution could have produced
		st.violate("bank: pair %d (wallets %d and %d) read as %d + %d = %d < 0 in a committed transaction (kind %d)", p, a, b, ba, bb, ba+bb, kind)
	}
	st.add(t, "", "")
	return t
}

// pairGame is the scenario of issue 54, round after round with a barrier so that the two transactions overlap: both read, over two wallets on
// two groups, how many hold 1000; each that sees two zeroes its own wallet. Serial executions end with exactly one zero; both zero is the anomaly.
type pairResult struct {
	round          int
	aCommit        bool
	bCommit        bool
	aErr, bErr     string
	groupA, groupB int
}

func (w *worker) pairRound(ctx context.Context, round int, other *worker, hint bool) pairResult {
	ida, idb := w.cl.gameIDs[round][0], w.cl.gameIDs[round][1]
	res := pairResult{round: round}
	var barrier sync.WaitGroup
	barrier.Add(2)
	run := func(me *worker, mine int, commit *bool, errs *string) {
		defer barrier.Done()
		if err := me.ensureConn(ctx); err != nil {
			*errs = err.Error()
			return
		}
		fail := func(err error) {
			*errs = err.Error()
			rb, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = me.conn.Exec(rb, "ROLLBACK")
			cancel()
		}
		if _, err := me.exec(ctx, "BEGIN ISOLATION LEVEL SERIALIZABLE"); err != nil {
			fail(err)
			return
		}
		if hint {
			if _, err := me.exec(ctx, "SET LOCAL kingres_shard.cross_group = on"); err != nil {
				fail(err)
				return
			}
		}
		c, cancel := context.WithTimeout(ctx, me.cfg.StmtTimeout)
		defer cancel()
		var n int
		if err := me.conn.QueryRow(c, `SELECT count(*) FROM public.xg_pair WHERE id IN ($1, $2) AND bal = 1000`, ida, idb).Scan(&n); err != nil {
			fail(err)
			return
		}
		time.Sleep(time.Duration(5+me.rng.Intn(15)) * time.Millisecond) // let the other one read too
		if n == 2 {
			if _, err := me.conn.Exec(c, `UPDATE public.xg_pair SET bal = 0 WHERE id = $1`, mine); err != nil {
				fail(err)
				return
			}
		}
		if tag, err := me.exec(ctx, "COMMIT"); err != nil {
			fail(err)
			return
		} else if !commitTag(tag) {
			fail(errSilentRollback)
			return
		}
		*commit = n == 2
	}
	go run(w, ida, &res.aCommit, &res.aErr)
	run(other, idb, &res.bCommit, &res.bErr)
	barrier.Wait()
	return res
}

// errSilentRollback is a COMMIT that returned the tag ROLLBACK (a doomed transaction block): no error, but nothing was committed.
var errSilentRollback = &pgconn.PgError{Code: "40001", Message: "COMMIT returned the command tag ROLLBACK"}

func commitTag(tag pgconn.CommandTag) bool { return tag.String() == "COMMIT" }
