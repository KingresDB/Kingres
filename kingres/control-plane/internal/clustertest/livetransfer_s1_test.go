// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// Gating trial S1 of phase 24 (design sections 11 and 22, M1): the throughput of the applier. A recorded stream of source transactions (inserts, updates and deletes of
// two hash-distributed tables, a few events each) is applied through the router by the service role's session after SET ROLE, grouped into cluster transactions of
// 1, 10, 100 and 1000 source transactions, every statement of a group queued in one pipeline (one round trip), a fenced progress row in the same transaction. The gate
// is 2,000 source transactions a second. The trial measures the statement forms that V4's probe found the router accepts (design section 11 named forms the router
// refuses: UPDATE ... FROM unnest and DELETE ... USING unnest).
//
// KINGRES_S1_TXNS sets the length of the stream per setting (default 6000), KINGRES_S1_GROUPS the group sizes ("1,10,100,1000").

type s1Event struct {
	table  string // "s1orders" or "s1items"
	op     byte   // 'c', 'u', 'd'
	id     int64
	tenant int
	v      string
}

type s1Txn struct{ events []s1Event }

// s1Stream makes a stream of n source transactions over the keys already in the tables (live) and returns it with the model after it: key -> v per table.
func s1Stream(rng *rand.Rand, n int, live map[string]map[int64]string, next map[string]*int64) []s1Txn {
	tables := []string{"s1orders", "s1items"}
	liveKeys := map[string][]int64{}
	for _, t := range tables {
		for k := range live[t] {
			liveKeys[t] = append(liveKeys[t], k)
		}
		sort.Slice(liveKeys[t], func(i, j int) bool { return liveKeys[t][i] < liveKeys[t][j] })
	}
	var out []s1Txn
	for i := 0; i < n; i++ {
		var tx s1Txn
		ne := 1 + rng.Intn(5) // 1 to 5 events, mean 3
		for j := 0; j < ne; j++ {
			tb := tables[rng.Intn(2)]
			r := rng.Intn(100)
			switch {
			case r < 45 || len(liveKeys[tb]) == 0: // insert
				*next[tb]++
				id := *next[tb]
				v := "v" + strconv.FormatInt(id, 36) + strings.Repeat("x", rng.Intn(40))
				tx.events = append(tx.events, s1Event{table: tb, op: 'c', id: id, tenant: int(id % 7), v: v})
				live[tb][id] = v
				liveKeys[tb] = append(liveKeys[tb], id)
			case r < 90: // update of a live key
				k := liveKeys[tb][rng.Intn(len(liveKeys[tb]))]
				v := "u" + strconv.Itoa(rng.Intn(1000000)) + strings.Repeat("y", rng.Intn(30))
				tx.events = append(tx.events, s1Event{table: tb, op: 'u', id: k, tenant: int(k % 7), v: v})
				live[tb][k] = v
			default: // delete of a live key
				idx := rng.Intn(len(liveKeys[tb]))
				k := liveKeys[tb][idx]
				liveKeys[tb][idx] = liveKeys[tb][len(liveKeys[tb])-1]
				liveKeys[tb] = liveKeys[tb][:len(liveKeys[tb])-1]
				tx.events = append(tx.events, s1Event{table: tb, op: 'd', id: k})
				delete(live[tb], k)
			}
		}
		out = append(out, tx)
	}
	return out
}

// s1Plan turns the events of a group of source transactions into statements in source order: only consecutive events of one table and kind merge, and a run is split
// at the first key that is already in it (the rule that a merged statement never holds a key twice).
type s1Stmt struct {
	sql  string
	args []any
	rows int64
}

func s1Plan(txns []s1Txn, ins map[string]string) []s1Stmt {
	var out []s1Stmt
	type run struct {
		table string
		op    byte
		keys  map[int64]bool
		ids   []string
		ten   []string
		vs    []string
		idn   []int64
	}
	var cur *run
	flush := func() {
		if cur == nil {
			return
		}
		switch cur.op {
		case 'c':
			out = append(out, s1Stmt{sql: ins[cur.table], args: []any{cur.ids, cur.ten, cur.vs}, rows: int64(len(cur.ids))})
		case 'd':
			out = append(out, s1Stmt{sql: "DELETE FROM public." + cur.table + " WHERE id = ANY($1::bigint[])", args: []any{cur.idn}, rows: int64(len(cur.idn))})
		}
		cur = nil
	}
	for _, tx := range txns {
		for _, e := range tx.events {
			if e.op == 'u' { // one statement a row, in a pipeline
				flush()
				out = append(out, s1Stmt{sql: "UPDATE public." + e.table + " SET tenant = $1, v = $2 WHERE id = $3::bigint", args: []any{strconv.Itoa(e.tenant), e.v, strconv.FormatInt(e.id, 10)}, rows: 1})
				continue
			}
			if cur != nil && (cur.table != e.table || cur.op != e.op || cur.keys[e.id]) {
				flush()
			}
			if cur == nil {
				cur = &run{table: e.table, op: e.op, keys: map[int64]bool{}}
			}
			cur.keys[e.id] = true
			switch e.op {
			case 'c':
				cur.ids = append(cur.ids, strconv.FormatInt(e.id, 10))
				cur.ten = append(cur.ten, strconv.Itoa(e.tenant))
				cur.vs = append(cur.vs, e.v)
			case 'd':
				cur.idn = append(cur.idn, e.id)
			}
		}
	}
	flush()
	return out
}

func TestLiveTransferS1ApplierThroughput(t *testing.T) {
	if os.Getenv("KINGRES_S1") == "" {
		t.Skip("the throughput trial S1 runs on request (KINGRES_S1=1)")
	}
	nTxns := 6000
	if s := os.Getenv("KINGRES_S1_TXNS"); s != "" {
		nTxns, _ = strconv.Atoi(s)
	}
	sizes := []int{1, 10, 100, 1000}
	if s := os.Getenv("KINGRES_S1_GROUPS"); s != "" {
		sizes = nil
		for _, f := range strings.Split(s, ",") {
			n, _ := strconv.Atoi(f)
			sizes = append(sizes, n)
		}
	}
	servers := 3
	if s := os.Getenv("KINGRES_S1_SERVERS"); s != "" {
		servers, _ = strconv.Atoi(s)
	}
	c := clustertest.FormTLS(t, servers, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "s1db", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	ctx := context.Background()
	leader.Expect(201, "POST", "/roles", map[string]any{"name": "s1user", "password": "S1-Passw0rd-user-1", "clusterRoles": []string{"kingres_ops"}})
	task := func(method, path string, body any) {
		t.Helper()
		out := leader.Expect(202, method, path, body)
		if res := leader.WaitTaskDone(clustertest.TaskID(out), 4*time.Minute); res["state"] != "done" {
			t.Fatalf("%s %s: %v", method, path, res["error"])
		}
	}
	q := func(sql string) { leader.Expect(200, "POST", "/query", map[string]any{"database": "s1db", "sql": sql}) }
	for _, tb := range []string{"s1orders", "s1items"} {
		q("create table public." + tb + " (id bigint primary key, tenant int not null, v text)")
		task("PUT", "/databases/s1db/schemas/public/tables/"+tb+"/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
	}
	// the progress row of the applier: a local table on the map group's primary (the cluster transaction that writes it and the distributed tables is one two-phase transaction)
	q("create schema kingres_transfer")
	q("create table kingres_transfer.progress (transfer_id bigint primary key, commit_lsn bigint not null, term bigint not null)")
	q("insert into kingres_transfer.progress values (1, 0, 1)")
	for i := range c.Nodes {
		conn := c.Nodes[i].ServicePG("s1db")
		_, _ = conn.Exec(ctx, "SET kingres_shard.enable_routing = off")
		for _, s := range []string{"GRANT USAGE ON SCHEMA public TO s1user", "GRANT SELECT, INSERT, UPDATE, DELETE ON public.s1orders, public.s1items TO s1user"} {
			if _, err := conn.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	{
		conn := c.Nodes[0].ServicePG("s1db")
		_, _ = conn.Exec(ctx, "SET kingres_shard.enable_routing = off")
		for _, s := range []string{"GRANT USAGE ON SCHEMA kingres_transfer TO s1user", "GRANT SELECT, UPDATE ON kingres_transfer.progress TO s1user"} {
			if _, err := conn.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	cols := []livetransfer.Col{{Name: "id", Type: "bigint"}, {Name: "tenant", Type: "int"}, {Name: "v", Type: "text"}}
	ins := map[string]string{}
	for _, tb := range []string{"s1orders", "s1items"} {
		s, err := livetransfer.InsertBatch("public", tb, cols)
		if err != nil {
			t.Fatal(err)
		}
		ins[tb] = s
	}
	coord := c.Nodes[0].ServicePG("s1db")
	next := map[string]*int64{"s1orders": new(int64), "s1items": new(int64)}
	live := map[string]map[int64]string{"s1orders": {}, "s1items": {}}
	// the base: 20000 rows of each table, through the same insert form, as the user
	{
		if _, err := coord.Exec(ctx, "BEGIN"); err != nil {
			t.Fatal(err)
		}
		_, _ = coord.Exec(ctx, "SET LOCAL ROLE s1user")
		for _, tb := range []string{"s1orders", "s1items"} {
			for from := 1; from <= 20000; from += 2000 {
				var a, b, v []string
				for id := from; id < from+2000; id++ {
					a = append(a, strconv.Itoa(id))
					b = append(b, strconv.Itoa(id%7))
					val := "base" + strconv.Itoa(id)
					v = append(v, val)
					live[tb][int64(id)] = val
				}
				if _, err := coord.Exec(ctx, ins[tb], a, b, v); err != nil {
					t.Fatal(err)
				}
			}
			*next[tb] = 20000
		}
		if _, err := coord.Exec(ctx, "COMMIT"); err != nil {
			t.Fatal(err)
		}
	}
	rng := rand.New(rand.NewSource(24))
	var lsn int64
	results := []string{}
	for _, g := range sizes {
		stream := s1Stream(rng, nTxns, live, next)
		var nEvents, nStmts int
		var cluster int
		start := time.Now()
		for off := 0; off < len(stream); off += g {
			end := off + g
			if end > len(stream) {
				end = len(stream)
			}
			var stmts []s1Stmt
			if os.Getenv("KINGRES_S1_MODE") == "coalesce" {
				stmts = s1PlanCoalesced(stream[off:end], ins, 1000)
			} else {
				stmts = s1Plan(stream[off:end], ins)
			}
			nStmts += len(stmts)
			for _, tx := range stream[off:end] {
				nEvents += len(tx.events)
			}
			prev := lsn
			lsn += int64(end - off)
			b := &pgx.Batch{}
			b.Queue("BEGIN")
			b.Queue("SET LOCAL ROLE s1user")
			b.Queue("SELECT commit_lsn, term FROM kingres_transfer.progress WHERE transfer_id = $1 FOR UPDATE", int64(1))
			for _, s := range stmts {
				b.Queue(s.sql, s.args...)
			}
			b.Queue("UPDATE kingres_transfer.progress SET commit_lsn = $1 WHERE transfer_id = $2 AND commit_lsn = $3 AND term = $4", lsn, int64(1), prev, int64(1))
			b.Queue("COMMIT")
			res := coord.SendBatch(ctx, b)
			var berr error
			for i := 0; i < 2+1+len(stmts)+1+1 && berr == nil; i++ {
				if i == 2 {
					var l, tm int64
					berr = res.QueryRow().Scan(&l, &tm)
					if berr == nil && l != prev {
						berr = fmt.Errorf("fence: progress %d, expected %d", l, prev)
					}
					continue
				}
				tag, e := res.Exec()
				berr = e
				if berr == nil && i >= 3 && i < 3+len(stmts) && tag.RowsAffected() != stmts[i-3].rows {
					berr = fmt.Errorf("row_missing: %q affected %d rows, wanted %d", stmts[i-3].sql, tag.RowsAffected(), stmts[i-3].rows)
				}
			}
			_ = res.Close()
			if berr != nil {
				_, _ = coord.Exec(ctx, "ROLLBACK")
				t.Fatalf("group size %d: cluster transaction %d: %v", g, cluster, berr)
			}
			cluster++
		}
		el := time.Since(start)
		rate := float64(len(stream)) / el.Seconds()
		line := fmt.Sprintf("S1 servers=%d applyGroupTx=%d: %d source transactions (%d events, %d statements, %d cluster transactions) in %.2fs = %.0f source tx/s, %.0f cluster tx/s",
			servers, g, len(stream), nEvents, nStmts, cluster, el.Seconds(), rate, float64(cluster)/el.Seconds())
		t.Log(line)
		results = append(results, line)
	}
	// the model: the tables hold exactly the model's rows
	for _, tb := range []string{"s1orders", "s1items"} {
		var n int
		var sumID int64
		var h int64
		if err := coord.QueryRow(ctx, "SELECT count(*), coalesce(sum(id), 0), coalesce(sum(hashtextextended(v, 0) % 1000003), 0) FROM public."+tb).Scan(&n, &sumID, &h); err != nil {
			t.Fatal(err)
		}
		var mSum, mh int64
		for k, v := range live[tb] {
			mSum += k
			_ = v
		}
		_ = mh
		t.Logf("model %s: %d rows sum(id) %d; table: %d rows sum(id) %d", tb, len(live[tb]), mSum, n, sumID)
		if n != len(live[tb]) || sumID != mSum {
			t.Errorf("%s differs from the model: %d rows (model %d), sum(id) %d (model %d)", tb, n, len(live[tb]), sumID, mSum)
		}
		// the values: every row of the model equals the table's
		rows, err := coord.Query(ctx, "SELECT id, v FROM public."+tb)
		if err != nil {
			t.Fatal(err)
		}
		bad := 0
		for rows.Next() {
			var id int64
			var v string
			_ = rows.Scan(&id, &v)
			if live[tb][id] != v {
				bad++
			}
		}
		rows.Close()
		if bad > 0 {
			t.Errorf("%s: %d rows differ in value from the model", tb, bad)
		}
	}
	t.Logf("S1 summary:\n%s", strings.Join(results, "\n"))
}

// s1PlanCoalesced is the plan of a group of source transactions by the net effect on every key (the whole group commits as one cluster transaction, so only the state at
// its end is seen): an insert that is deleted later in the group is not applied, several updates of a key are one, and the rows that exist already and change are
// written as a delete of their keys followed by the insert of the new rows (the router refuses UPDATE ... FROM unnest). Every statement carries one table's keys once.
func s1PlanCoalesced(txns []s1Txn, ins map[string]string, batchRows int) []s1Stmt {
	type net struct {
		kind byte // 'i' insert, 'r' replace (existing key, new row), 'd' delete
		ten  int
		v    string
	}
	state := map[string]map[int64]*net{}
	order := []string{}
	for _, tx := range txns {
		for _, e := range tx.events {
			m := state[e.table]
			if m == nil {
				m = map[int64]*net{}
				state[e.table] = m
				order = append(order, e.table)
			}
			s := m[e.id]
			switch e.op {
			case 'c':
				if s != nil && s.kind == 'd' { // a key deleted earlier in the group and inserted again: the existing row is replaced
					s.kind, s.ten, s.v = 'r', e.tenant, e.v
				} else {
					m[e.id] = &net{kind: 'i', ten: e.tenant, v: e.v}
				}
			case 'u':
				if s == nil {
					m[e.id] = &net{kind: 'r', ten: e.tenant, v: e.v}
				} else {
					s.ten, s.v = e.tenant, e.v
				}
			case 'd':
				switch {
				case s == nil || s.kind == 'r':
					m[e.id] = &net{kind: 'd'}
				case s.kind == 'i':
					delete(m, e.id)
				}
			}
		}
	}
	var out []s1Stmt
	for _, tb := range order {
		var del []int64
		var ids, ten, vs []string
		keys := make([]int64, 0, len(state[tb]))
		for k := range state[tb] {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
		for _, k := range keys {
			s := state[tb][k]
			if s.kind == 'd' || s.kind == 'r' {
				del = append(del, k)
			}
			if s.kind == 'i' || s.kind == 'r' {
				ids = append(ids, strconv.FormatInt(k, 10))
				ten = append(ten, strconv.Itoa(s.ten))
				vs = append(vs, s.v)
			}
		}
		for len(del) > 0 {
			n := min(batchRows, len(del))
			out = append(out, s1Stmt{sql: "DELETE FROM public." + tb + " WHERE id = ANY($1::bigint[])", args: []any{del[:n]}, rows: int64(n)})
			del = del[n:]
		}
		for len(ids) > 0 {
			n := min(batchRows, len(ids))
			out = append(out, s1Stmt{sql: ins[tb], args: []any{ids[:n], ten[:n], vs[:n]}, rows: int64(n)})
			ids, ten, vs = ids[n:], ten[n:], vs[n:]
		}
	}
	return out
}
