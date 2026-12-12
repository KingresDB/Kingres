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

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/applier"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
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

// s1CCE converts the events of a source transaction to the common change-event format (structure ids 1 and 2).
func s1CCE(txns []s1Txn, lsn *uint64) []*cce.Txn {
	id := map[string]int{"s1orders": 1, "s1items": 2}
	var out []*cce.Txn
	for _, tx := range txns {
		*lsn++
		t := &cce.Txn{ID: strconv.FormatUint(*lsn, 10), Position: cce.PostgresPosition(*lsn), Seq: *lsn, Final: true}
		for _, e := range tx.events {
			row := cce.Row{cce.T(strconv.FormatInt(e.id, 10)), cce.T(strconv.Itoa(e.tenant)), cce.T(e.v)}
			ev := cce.Event{Op: cce.Op(e.op), StructureID: id[e.table]}
			switch e.op {
			case 'c':
				ev.After = row
			case 'u':
				ev.Before = cce.Row{cce.T(strconv.FormatInt(e.id, 10)), cce.U, cce.U}
				ev.After = row
			default:
				ev.Before = cce.Row{cce.T(strconv.FormatInt(e.id, 10)), cce.U, cce.U}
			}
			t.Events = append(t.Events, ev)
		}
		out = append(out, t)
	}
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
	q("create table kingres_transfer.progress (transfer_id bigint primary key, commit_lsn pg_lsn not null, term bigint not null, commit_seq bigint not null default 0)")
	q("insert into kingres_transfer.progress values (1, '0/0', 1, 0)")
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
	var lsn uint64
	mkTable := func(id int, name string) *applier.Table {
		return &applier.Table{Schema: "public", Name: name, Types: []string{"bigint", "int", "text"}, Path: applier.PathNet,
			Structure: &cce.Structure{ID: id, Table: cce.TableName{Schema: "public", Name: name}, Columns: []cce.Column{{Name: "id", KeyOrdinal: 1, SourceType: "bigint"}, {Name: "tenant", SourceType: "int"}, {Name: "v", SourceType: "text"}}}}
	}
	ap := &applier.Applier{
		Planner: &applier.Planner{Tables: map[int]*applier.Table{1: mkTable(1, "s1orders"), 2: mkTable(2, "s1items")}, BatchRows: 1000},
		Store:   applier.PGTransferStore{TransferID: 1}, Role: "s1user", Term: 1,
	}
	if os.Getenv("KINGRES_S1_MODE") == "rowwise" {
		for _, tb := range ap.Planner.Tables {
			tb.Path = applier.PathRowwise
		}
	}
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
			for _, tx := range stream[off:end] {
				nEvents += len(tx.events)
			}
			res, err := ap.ApplyGroup(ctx, coord, s1CCE(stream[off:end], &lsn))
			if err != nil {
				_, _ = coord.Exec(ctx, "ROLLBACK")
				t.Fatalf("group size %d: cluster transaction %d: %v", g, cluster, err)
			}
			nStmts += res.Statements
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
