// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

// DB is one connection to the entry point of a node, simple protocol, literal
// statements only.
type DB interface {
	Exec(ctx context.Context, sql string) error
	// Ints returns the first column of every row.
	Ints(ctx context.Context, sql string) ([]int64, error)
	// Pairs returns the first two columns of every row.
	Pairs(ctx context.Context, sql string) ([][2]int64, error)
	Close()
}

// Opener connects to node i. A failure to connect is an error that nothing was
// sent (the Store wraps it).
type Opener func(ctx context.Context, node int) (DB, error)

// Admin is the REST API of one node (clustertest.Node implements it).
type Admin interface {
	Do(method, path string, body any, headers map[string]string) (int, map[string]any)
	WaitTask(id any, d time.Duration) map[string]any
}

// Keys hands out the keys of the distributed table of the phase 8 harness,
// by group (avharness.Layout implements it).
type Keys interface {
	Groups() []int
	Take(group int) (int64, error)
}

// StoreConfig configures the Store.
type StoreConfig struct {
	Nodes   int
	Open    Opener
	Keys    Keys
	Admin   func() Admin // the REST API of a node that answers; nil: no ledger
	DB      string       // the database, "av"
	Accts   int          // number of accounts of H-bank
	Opening int64        // opening balance of an account (1000)
	// Instances lists the probe targets: "host:port" of an instance with its group, filled by the world.
	Instances func() []chaos.ProbeTarget
	// OpenAt connects to an instance by "host:port" (probe writes and the final read of the probe table).
	OpenAt func(ctx context.Context, hostport string) (DB, error)
	// Primaries lists the host:port of the running primary of every group (for the final read of the probe table).
	Primaries func() []string
}

// Store is the chaos.Store over SQL against the entry points. Group g of the
// workloads is the g-th group of the key layout and runs on node g (a cluster
// of one group per server, as the harness forms it).
type Store struct {
	cfg  StoreConfig
	next atomic.Int64

	mu       sync.Mutex
	acct     []int64 // account index -> key
	twinKey  map[int64]string
	twinTx   atomic.Int64
	ledgerID atomic.Int64
	seqK     atomic.Int64
}

// NewStore makes a Store; Setup must run once before the workloads.
func NewStore(cfg StoreConfig) *Store {
	if cfg.DB == "" {
		cfg.DB = "av"
	}
	if cfg.Opening == 0 {
		cfg.Opening = 1000
	}
	if cfg.Accts == 0 {
		cfg.Accts = 12
	}
	return &Store{cfg: cfg, twinKey: map[int64]string{}}
}

// The tables of the workloads (public schema of the database).
const (
	TableAppend = "chaos_append"
	TableBank   = "chaos_bank"
	TableSeq    = "chaos_seqvals"
	TableReg    = "bench_reg"
	TableProbe  = "chaos_probe"
	TableLedger = "chaos_ledger"
)

// SetupSQL is the DDL of the distributed tables (run once on any node) with
// the column each is hashed on.
var SetupSQL = []struct{ Table, DDL, Column string }{
	{TableAppend, "CREATE TABLE public.chaos_append (v bigint PRIMARY KEY)", "v"},
	{TableBank, "CREATE TABLE public.chaos_bank (id bigint PRIMARY KEY, bal bigint NOT NULL)", "id"},
	{TableSeq, "CREATE TABLE public.chaos_seqvals (k bigint PRIMARY KEY, grp int NOT NULL, v bigint NOT NULL)", "k"},
	{TableReg, chaos.RegisterSchema, "k"},
}

// NodeSQL (run once on each node of a fresh cluster) is the DDL of the objects that live on every node by themselves: a
// sequence (H-seq), a table that H-probe writes to (replicated to the
// standbys by the WAL), and the ledger table of a group.
var NodeSQL = []string{
	"CREATE SEQUENCE public.chaos_seq",
	"CREATE TABLE public.chaos_probe (v bigint PRIMARY KEY)",
	"CREATE TABLE public.chaos_ledger (id bigint PRIMARY KEY, v bigint NOT NULL)",
	"SELECT kingres.ledger_enable('public.chaos_ledger'::regclass, 'append_only')",
}

// Setup creates the opening state of the accounts, after the tables exist.
func (s *Store) Setup(ctx context.Context) error {
	ng := len(s.cfg.Keys.Groups())
	if ng == 0 {
		return errors.New("avworld: the key layout has no group")
	}
	db, err := s.cfg.Open(ctx, 0)
	if err != nil {
		return err
	}
	defer db.Close()
	s.acct = make([]int64, s.cfg.Accts)
	var vals []string
	for i := range s.acct {
		k, err := s.cfg.Keys.Take(s.cfg.Keys.Groups()[i%ng])
		if err != nil {
			return err
		}
		s.acct[i] = k
		vals = append(vals, fmt.Sprintf("(%d, %d)", k, s.cfg.Opening))
	}
	return db.Exec(ctx, "INSERT INTO public.chaos_bank (id, bal) VALUES "+strings.Join(vals, ", "))
}

// entry opens a connection to the next node in turn; a failure to connect
// means nothing was sent.
func (s *Store) entry(ctx context.Context) (DB, error) {
	return s.entryAt(ctx, int(s.next.Add(1))%s.cfg.Nodes)
}

func (s *Store) entryAt(ctx context.Context, node int) (DB, error) {
	db, err := s.cfg.Open(ctx, node)
	if err != nil {
		return nil, &chaos.NotSentError{Err: err}
	}
	return db, nil
}

// inTx runs the statements in one transaction. An error before COMMIT is
// sent means the transaction is rolled back (it did not happen); an error of
// COMMIT is returned as is, because a commit that failed may have been decided.
func inTx(ctx context.Context, db DB, stmts ...string) error {
	if err := db.Exec(ctx, "BEGIN"); err != nil {
		return &chaos.NotSentError{Err: err}
	}
	for _, q := range stmts {
		if err := db.Exec(ctx, q); err != nil {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = db.Exec(rctx, "ROLLBACK")
			cancel()
			return &chaos.NotSentError{Err: err}
		}
	}
	return db.Exec(ctx, "COMMIT")
}

func (s *Store) Append(ctx context.Context, v int64) error {
	db, err := s.entry(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Exec(ctx, fmt.Sprintf("INSERT INTO public.chaos_append (v) VALUES (%d)", v))
}

func (s *Store) AppendFinal(ctx context.Context) ([]int64, error) {
	db, err := s.entry(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return db.Ints(ctx, "SELECT v FROM public.chaos_append")
}

// TwinInsert writes two rows with the key into two groups of the harness table
// av_rows, in one distributed transaction.
func (s *Store) TwinInsert(ctx context.Context, key string) error {
	groups := s.cfg.Keys.Groups()
	if len(groups) < 2 {
		return errors.New("avworld: twin needs two groups")
	}
	tx := s.twinTx.Add(1)
	s.mu.Lock()
	s.twinKey[tx] = key
	s.mu.Unlock()
	a := groups[int(tx)%len(groups)]
	b := groups[(int(tx)+1)%len(groups)]
	k1, err := s.cfg.Keys.Take(a)
	if err != nil {
		return &chaos.NotSentError{Err: err}
	}
	k2, err := s.cfg.Keys.Take(b)
	if err != nil {
		return &chaos.NotSentError{Err: err}
	}
	db, err := s.entry(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	return inTx(ctx, db, fmt.Sprintf("INSERT INTO public.av_rows (k, tx, part) VALUES (%d, %d, 0), (%d, %d, 1)", k1, tx, k2, tx))
}

func (s *Store) TwinFinal(ctx context.Context) (map[string]int, error) {
	db, err := s.entry(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Pairs(ctx, "SELECT tx, count(*) FROM public.av_rows GROUP BY tx")
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rows {
		k, ok := s.twinKey[r[0]]
		if !ok {
			k = fmt.Sprintf("tx%d", r[0])
		}
		out[k] = int(r[1])
	}
	return out, nil
}

func (s *Store) Transfer(ctx context.Context, from, to int, amount int64) error {
	if from < 0 || to < 0 || from >= len(s.acct) || to >= len(s.acct) {
		return fmt.Errorf("avworld: account %d or %d does not exist", from, to)
	}
	db, err := s.entry(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	return inTx(ctx, db,
		fmt.Sprintf("UPDATE public.chaos_bank SET bal = bal - %d WHERE id = %d", amount, s.acct[from]),
		fmt.Sprintf("UPDATE public.chaos_bank SET bal = bal + %d WHERE id = %d", amount, s.acct[to]))
}

func (s *Store) BankFinal(ctx context.Context) (sum, initial int64, err error) {
	db, err := s.entry(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer db.Close()
	v, err := db.Ints(ctx, "SELECT coalesce(sum(bal), 0)::bigint FROM public.chaos_bank")
	if err != nil || len(v) != 1 {
		return 0, 0, fmt.Errorf("sum of the balances: %v %v", v, err)
	}
	return v[0], int64(len(s.acct)) * s.cfg.Opening, nil
}

// NextVal takes the next value of the sequence of the node that runs the
// group and stores it, in one transaction.
func (s *Store) NextVal(ctx context.Context, group int) (int64, error) {
	db, err := s.entryAt(ctx, group%s.cfg.Nodes)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	if err := db.Exec(ctx, "BEGIN"); err != nil {
		return 0, &chaos.NotSentError{Err: err}
	}
	v, err := db.Ints(ctx, "SELECT nextval('public.chaos_seq')")
	if err != nil || len(v) != 1 {
		_ = db.Exec(context.WithoutCancel(ctx), "ROLLBACK")
		if err == nil {
			err = errors.New("nextval returned no row")
		}
		return 0, &chaos.NotSentError{Err: err}
	}
	k := s.seqK.Add(1)
	if err := db.Exec(ctx, fmt.Sprintf("INSERT INTO public.chaos_seqvals (k, grp, v) VALUES (%d, %d, %d)", k, group, v[0])); err != nil {
		_ = db.Exec(context.WithoutCancel(ctx), "ROLLBACK")
		return 0, &chaos.NotSentError{Err: err}
	}
	if err := db.Exec(ctx, "COMMIT"); err != nil {
		return 0, err
	}
	return v[0], nil
}

func (s *Store) LedgerInsert(ctx context.Context, group int, value int64) error {
	db, err := s.entryAt(ctx, group%s.cfg.Nodes)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Exec(ctx, fmt.Sprintf("INSERT INTO public.chaos_ledger (id, v) VALUES (%d, %d)", s.ledgerID.Add(1), value))
}

func (s *Store) admin() (Admin, error) {
	if s.cfg.Admin == nil {
		return nil, errors.New("avworld: no REST API for the ledger")
	}
	a := s.cfg.Admin()
	if a == nil {
		return nil, errors.New("avworld: no node answers the REST API")
	}
	return a, nil
}

// chainHeight reads the chain length of a group from a new digest.
func (s *Store) chainHeight(group int) (int, error) {
	a, err := s.admin()
	if err != nil {
		return 0, err
	}
	gids := s.cfg.Keys.Groups()
	if group < 0 || group >= len(gids) {
		return 0, fmt.Errorf("group %d is not in the layout", group)
	}
	st, body := a.Do("POST", "/databases/"+s.cfg.DB+"/ledger/digests", nil, nil)
	if st == 409 { // no ledger entry anywhere yet (the digest before the first write): a chain of height 0
		return 0, nil
	}
	if st != 201 {
		return 0, fmt.Errorf("generating a digest: status %d: %v", st, body)
	}
	chains, _ := body["chains"].([]any)
	for _, c := range chains {
		m, _ := c.(map[string]any)
		if id, _ := m["shardGroupId"].(float64); int(id) == gids[group] {
			h, _ := m["blockHeight"].(float64)
			return int(h), nil
		}
	}
	return 0, nil // the group has no entry yet: its chain has height 0
}

// LedgerExport takes a digest to the client machine (it is what the
// verification is later compared with) and returns the chain length.
func (s *Store) LedgerExport(ctx context.Context, group int) (int, error) {
	return s.chainHeight(group)
}

// LedgerFinal verifies the chain of the group with the product's own
// verification and reads the rows of the ledger table in chain order.
func (s *Store) LedgerFinal(ctx context.Context, group int) (chaos.LedgerChain, error) {
	var out chaos.LedgerChain
	a, err := s.admin()
	if err != nil {
		return out, err
	}
	height, err := s.chainHeight(group) // closes the open block
	if err != nil {
		return out, err
	}
	if height == 0 { // nothing was entered: nothing to verify
		out.VerifyOK = true
		return s.ledgerValues(ctx, group, out)
	}
	st, body := a.Do("POST", "/databases/"+s.cfg.DB+"/ledger/verifications", map[string]any{}, nil)
	if st != 202 {
		return out, fmt.Errorf("starting the verification: status %d: %v", st, body)
	}
	task := a.WaitTask(body["id"], 10*time.Minute)
	out.VerifyOK = task["state"] == "done"
	if st, vb := a.Do("GET", "/databases/"+s.cfg.DB+"/ledger/verifications?limit=1", nil, nil); st == 200 {
		if items, _ := vb["items"].([]any); len(items) == 1 {
			m, _ := items[0].(map[string]any)
			if n, _ := m["inconsistencies"].(float64); n > 0 {
				out.VerifyOK = false
			}
		}
	}
	if st, ab := a.Do("GET", "/alerts?limit=200", nil, nil); st == 200 {
		items, _ := ab["items"].([]any)
		for _, it := range items {
			if strings.Contains(fmt.Sprint(it), "ledgerChainDiverged") {
				out.Alert = true
			}
		}
	}
	return s.ledgerValues(ctx, group, out)
}

// ledgerValues reads the rows of the ledger table of the group in chain order.
func (s *Store) ledgerValues(ctx context.Context, group int, out chaos.LedgerChain) (chaos.LedgerChain, error) {
	db, err := s.entryAt(ctx, group%s.cfg.Nodes)
	if err != nil {
		return out, err
	}
	defer db.Close()
	out.Values, err = db.Ints(ctx, "SELECT v FROM public.chaos_ledger ORDER BY id")
	return out, err
}

// Probe writes through the instance's own port with a short statement timeout.
func (s *Store) Probe(ctx context.Context, host string, group int, value int64) error {
	if s.cfg.OpenAt == nil {
		return errors.New("avworld: no way to reach an instance")
	}
	db, err := s.cfg.OpenAt(ctx, host)
	if err != nil {
		return &chaos.NotSentError{Err: err}
	}
	defer db.Close()
	if err := db.Exec(ctx, "SET statement_timeout = '2s'"); err != nil {
		return &chaos.NotSentError{Err: err}
	}
	return db.Exec(ctx, fmt.Sprintf("INSERT INTO public.chaos_probe (v) VALUES (%d)", value))
}

// ProbeFinal reads the probe table on every running primary and returns the
// union of the values.
func (s *Store) ProbeFinal(ctx context.Context) ([]int64, error) {
	if s.cfg.OpenAt == nil || s.cfg.Primaries == nil {
		return nil, errors.New("avworld: no way to reach the primaries")
	}
	seen := map[int64]bool{}
	var out []int64
	for _, hp := range s.cfg.Primaries() {
		db, err := s.cfg.OpenAt(ctx, hp)
		if err != nil {
			return nil, fmt.Errorf("the primary at %s: %w", hp, err)
		}
		v, err := db.Ints(ctx, "SELECT v FROM public.chaos_probe")
		db.Close()
		if err != nil {
			return nil, fmt.Errorf("the primary at %s: %w", hp, err)
		}
		for _, x := range v {
			if !seen[x] {
				seen[x] = true
				out = append(out, x)
			}
		}
	}
	return out, nil
}

var _ chaos.Store = (*Store)(nil)
