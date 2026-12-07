// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// TableName is the distributed table of the workload: one row per (transaction, group) pair planned by a write.
const (
	TableName = "av_rows"
	tableDDL  = `CREATE TABLE public.av_rows (k bigint PRIMARY KEY, tx bigint NOT NULL, part int NOT NULL)`
)

// PGStore is a Store over the nodes of a real cluster. Client process p talks to node p mod number of nodes, so every
// node is the origin of distributed transactions and the coordinator of cross-group reads. Statements are sent with
// the simple protocol and literal numbers: nothing depends on how the distributed planner treats prepared
// statements.
type PGStore struct {
	nodes []*clustertest.Node
	db    string

	mu    sync.Mutex
	pw    map[int]string
	conns map[int]*pgx.Conn
	pre   map[int][]string // SQL run on the connection of a process before each of its writes
	errs  map[int]int      // connections dropped after an error, per process
}

// NewPGStore makes a store over nodes (the service role of each node, database db).
func NewPGStore(nodes []*clustertest.Node, db string) (*PGStore, error) {
	s := &PGStore{nodes: nodes, db: db, pw: map[int]string{}, conns: map[int]*pgx.Conn{}, pre: map[int][]string{}, errs: map[int]int{}}
	for i, n := range nodes {
		b, err := os.ReadFile(filepath.Join(n.DataDir, "service-credentials"))
		if err != nil {
			return nil, fmt.Errorf("avharness: service credentials of node %d: %w", n.Index, err)
		}
		s.pw[i] = strings.TrimSpace(string(b))
	}
	return s, nil
}

func (s *PGStore) Entries() int { return len(s.nodes) }
func (s *PGStore) ReadShapes() []string {
	return []string{ShapeWindow, ShapeScan, ShapeOrdered, ShapeKeys}
}
func (s *PGStore) WriteShapes() []string {
	return []string{WriteMultiRow, WriteStatements, WriteAutocommit, WriteUnnest}
}

// SetPre sets the SQL a process runs before each write (a session setting such as a fault point); nil clears it.
// The setting is applied to the connection at the process's next write and again after a reconnect.
func (s *PGStore) SetPre(process int, stmts ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(stmts) == 0 {
		delete(s.pre, process)
		// a session setting that was made stays on the connection: drop the connection so the next one is clean
		if c := s.conns[process]; c != nil {
			go func() { _ = c.Close(context.Background()) }()
			delete(s.conns, process)
		}
		return
	}
	s.pre[process] = stmts
}

func (s *PGStore) connect(ctx context.Context, i int) (*pgx.Conn, error) {
	n := s.nodes[i]
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return nil, err
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password = "127.0.0.1", uint16(n.PGPort), s.db, "kingresd", s.pw[i] //nolint:gosec // test ports
	cfg.TLSConfig, cfg.Fallbacks, cfg.ConnectTimeout = nil, nil, 5*time.Second
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	return pgx.ConnectConfig(ctx, cfg)
}

// conn returns the connection of the process, making it when needed.
func (s *PGStore) conn(ctx context.Context, process int) (*pgx.Conn, error) {
	s.mu.Lock()
	c := s.conns[process]
	s.mu.Unlock()
	if c != nil && !c.IsClosed() {
		return c, nil
	}
	c, err := s.connect(ctx, process%len(s.nodes))
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.conns[process] = c
	s.mu.Unlock()
	return c, nil
}

func (s *PGStore) drop(process int) {
	s.mu.Lock()
	s.errs[process]++
	c := s.conns[process]
	delete(s.conns, process)
	s.mu.Unlock()
	if c != nil {
		go func() { _ = c.Close(context.Background()) }()
	}
}

// Close closes every connection.
func (s *PGStore) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p, c := range s.conns {
		_ = c.Close(context.Background())
		delete(s.conns, p)
	}
}

func insertSQL(w WriteSpec, rows []Row) string {
	var sb strings.Builder
	sb.WriteString("INSERT INTO public.av_rows (k, tx, part) VALUES ")
	for i, r := range rows {
		if i > 0 {
			sb.WriteString(", ")
		}
		fmt.Fprintf(&sb, "(%d, %d, %d)", r.K, w.Tx, r.G)
	}
	return sb.String()
}

func unnestSQL(w WriteSpec) string {
	var ks, ps []string
	for _, r := range w.Rows {
		ks = append(ks, fmt.Sprint(r.K))
		ps = append(ps, fmt.Sprint(r.G))
	}
	return fmt.Sprintf("INSERT INTO public.av_rows (k, tx, part) SELECT k, %d, p FROM unnest('{%s}'::bigint[], '{%s}'::int[]) AS u(k, p)", w.Tx, strings.Join(ks, ","), strings.Join(ps, ","))
}

// Write implements Store. Errors before COMMIT is sent are definite (the transaction is rolled back); an error of
// COMMIT, of an autocommit statement, or a lost connection after COMMIT is indeterminate.
func (s *PGStore) Write(ctx context.Context, process int, w WriteSpec) error {
	c, err := s.conn(ctx, process)
	if err != nil {
		return Definite(err)
	}
	s.mu.Lock()
	pre := append([]string(nil), s.pre[process]...)
	s.mu.Unlock()
	for _, q := range pre {
		if _, err := c.Exec(ctx, q); err != nil {
			s.drop(process)
			return Definite(err)
		}
	}
	if w.Retire {
		return s.explicit(ctx, process, c, []string{fmt.Sprintf("DELETE FROM public.av_rows WHERE tx = %d", w.Tx)})
	}
	switch w.Shape {
	case WriteAutocommit:
		if _, err := c.Exec(ctx, insertSQL(w, w.Rows)); err != nil {
			s.drop(process)
			return err
		}
		return nil
	case WriteStatements:
		var qs []string
		for _, r := range w.Rows {
			qs = append(qs, insertSQL(w, []Row{r}))
		}
		return s.explicit(ctx, process, c, qs)
	case WriteUnnest:
		return s.explicit(ctx, process, c, []string{unnestSQL(w)})
	default:
		return s.explicit(ctx, process, c, []string{insertSQL(w, w.Rows)})
	}
}

func (s *PGStore) explicit(ctx context.Context, process int, c *pgx.Conn, qs []string) error {
	tx, err := c.Begin(ctx)
	if err != nil {
		s.drop(process)
		return Definite(err)
	}
	for _, q := range qs {
		if _, err := tx.Exec(ctx, q); err != nil {
			rctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = tx.Rollback(rctx)
			cancel()
			s.drop(process)
			return Definite(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.drop(process)
		return err // a commit that failed may have been decided
	}
	return nil
}

func collect(rows pgx.Rows) ([]Seen, error) {
	defer rows.Close()
	by := map[int64][]int64{}
	for rows.Next() {
		var tx, k int64
		if err := rows.Scan(&tx, &k); err != nil {
			return nil, err
		}
		by[tx] = append(by[tx], k)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return toSeen(by), nil
}

func toSeen(by map[int64][]int64) []Seen {
	out := make([]Seen, 0, len(by))
	for tx, keys := range by {
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		out = append(out, Seen{Tx: tx, Keys: keys})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tx < out[j].Tx })
	return out
}

func collectAgg(rows pgx.Rows) ([]Seen, error) {
	defer rows.Close()
	by := map[int64][]int64{}
	for rows.Next() {
		var tx int64
		var keys []int64
		if err := rows.Scan(&tx, &keys); err != nil {
			return nil, err
		}
		by[tx] = append(by[tx], keys...)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return toSeen(by), nil
}

// Read implements Store.
func (s *PGStore) Read(ctx context.Context, process int, r ReadSpec) ([]Seen, error) {
	c, err := s.conn(ctx, process)
	if err != nil {
		return nil, err
	}
	var seen []Seen
	switch r.Shape {
	case ShapeScan:
		var rows pgx.Rows
		if rows, err = c.Query(ctx, fmt.Sprintf("SELECT tx, k FROM public.av_rows WHERE tx >= %d", r.Lo)); err == nil {
			seen, err = collect(rows)
		}
	case ShapeOrdered:
		var rows pgx.Rows
		if rows, err = c.Query(ctx, fmt.Sprintf("SELECT tx, array_agg(k) FROM (SELECT tx, k FROM public.av_rows WHERE tx >= %d ORDER BY k) s GROUP BY tx", r.Lo)); err == nil {
			seen, err = collectAgg(rows)
		}
	case ShapeKeys:
		ks := make([]string, len(r.Keys))
		for i, k := range r.Keys {
			ks[i] = fmt.Sprint(k)
		}
		var rows pgx.Rows
		if rows, err = c.Query(ctx, fmt.Sprintf("SELECT tx, k FROM public.av_rows WHERE k = ANY('{%s}'::bigint[])", strings.Join(ks, ","))); err == nil {
			seen, err = collect(rows)
		}
	default:
		var rows pgx.Rows
		if rows, err = c.Query(ctx, fmt.Sprintf("SELECT tx, array_agg(k) FROM public.av_rows WHERE tx >= %d GROUP BY tx", r.Lo)); err == nil {
			seen, err = collectAgg(rows)
		}
	}
	if err != nil {
		s.drop(process)
		return nil, err
	}
	return seen, nil
}

// FinalRead implements Store: the whole table, through the first node that answers.
func (s *PGStore) FinalRead(ctx context.Context) ([]Seen, error) {
	var last error
	for i := range s.nodes {
		c, err := s.connect(ctx, i)
		if err != nil {
			last = err
			continue
		}
		rows, err := c.Query(ctx, "SELECT tx, k FROM public.av_rows")
		var seen []Seen
		if err == nil {
			seen, err = collect(rows)
		}
		_ = c.Close(context.Background())
		if err == nil {
			return seen, nil
		}
		last = err
	}
	if last == nil {
		last = errors.New("no node")
	}
	return nil, last
}

// Errors is the number of times the process had to drop its connection because of an error.
func (s *PGStore) Errors(process int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errs[process]
}
