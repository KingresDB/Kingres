// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// DB is the sharded database of the harness.
const DB = "av"

// Spec of the cluster of a harness run.
type Spec struct {
	Nodes   int  // servers, one group each (default 3)
	Buckets int  // buckets of the distributed table (default 24)
	Standby bool // one synchronous standby per group (needed by the failover nemesis; slower to form)
	Ledger  bool // the database is created with the ledger (mode optIn), so that tables can be put under ledger control
	// TimeShim makes the PostgreSQL instances load the clock shim (timeshim/kgtimeshim.c) so that ClockStep and VMPause
	// can move the clocks of one instance. Costs nothing when no nemesis uses it.
	TimeShim bool
	Extra    []string // further kingresd flags
	// Retain keeps the cluster after the test that formed it, for a package that shares one cluster between tests: the
	// caller then calls Destroy (from TestMain) and Use(t) at the start of every test.
	Retain bool
}

// Cluster is a formed cluster with the table and the store of the workload.
type Cluster struct {
	*clustertest.Cluster
	Spec   Spec
	Store  *PGStore
	Layout *Layout
	shims  map[int]*shim
}

// standbyFlags are the settings the standby tests of the repository use: a short grace period before a group stops
// waiting for its standby, and frequent monitor rounds.
var standbyFlags = []string{"-standby-sync-grace", "12s", "-monitor-interval", "3s", "-lease-duration", "6s", "-lease-renew", "1s", "-lease-margin", "2s"}

// Form builds the cluster, the database av, the distributed table and the key layout. It fails the test on error.
func Form(t testing.TB, spec Spec) *Cluster {
	t.Helper()
	if spec.Nodes == 0 {
		spec.Nodes = 3
	}
	if spec.Buckets == 0 {
		spec.Buckets = 24
	}
	h := &Cluster{Spec: spec, shims: map[int]*shim{}}
	h.Cluster = clustertest.FormEach(t, spec.Nodes, func(n *clustertest.Node) []string {
		extra := append([]string(nil), spec.Extra...)
		if spec.Standby {
			extra = append(extra, standbyFlags...)
		}
		if spec.TimeShim {
			s, err := newShim(n)
			if err != nil {
				t.Fatalf("clock shim for node %d: %v", n.Index, err)
			}
			h.shims[n.Index] = s
			extra = append(extra, "-pg-bin-dir", s.binDir)
		}
		return extra
	}, nil)
	leader := h.Leader()
	if spec.Standby {
		h.waitStandbys(t)
	}
	repl := map[string]any{}
	if spec.Standby {
		repl = map[string]any{"durability": "sync"}
	}
	create := map[string]any{"name": DB, "sharding": map[string]any{"enabled": true, "bucketCount": spec.Buckets}, "replication": repl}
	if spec.Ledger {
		create["ledger"] = map[string]any{"mode": "optIn"}
	}
	body := leader.Expect(202, "POST", "/databases", create)
	leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
	sc := leader.ServicePG(DB)
	ctx := context.Background()
	for _, q := range []string{tableDDL, `CREATE INDEX av_rows_tx ON public.av_rows (tx)`} {
		if _, err := sc.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	body = leader.Expect(202, "PUT", "/databases/"+DB+"/schemas/public/tables/"+TableName+"/distribution", map[string]any{"method": "hash", "distributionColumn": "k"})
	if got := leader.WaitTask(clustertest.TaskID(body), 5*time.Minute); got["state"] != "done" {
		t.Fatalf("distributing the table: %v\n%s", got, leader.LogTail(3000))
	}
	var err error
	if h.Layout, err = h.buildLayout(ctx, 90000); err != nil {
		t.Fatal(err)
	}
	if h.Store, err = NewPGStore(h.Nodes, DB); err != nil {
		t.Fatal(err)
	}
	if spec.Retain {
		h.Cluster.Retain()
	} else {
		t.Cleanup(h.Store.Close)
	}
	return h
}

// Use makes t the test that the nodes report failures to.
func (h *Cluster) Use(t testing.TB) { h.Cluster.Use(t) }

// Destroy closes the store and stops the cluster.
func (h *Cluster) Destroy() {
	if h.Store != nil {
		h.Store.Close()
	}
	h.Cluster.Destroy()
}

// buildLayout asks the catalog which group each of the keys 1..n lives in.
func (h *Cluster) buildLayout(ctx context.Context, n int) (*Layout, error) {
	var last error
	for try := 0; try < 30; try++ {
		sc := h.Leader().ServicePG(DB)
		rows, err := sc.Query(ctx, fmt.Sprintf(`SELECT g.k, b.group_id FROM generate_series(1, %d) AS g(k)
			JOIN kingres.buckets b ON b.table_name = 'public.av_rows'::regclass AND b.bucket = kingres.bucket_for('public.av_rows'::regclass, g.k::bigint)`, n))
		if err == nil {
			kg := map[int64]int{}
			for rows.Next() {
				var k int64
				var g int
				if err = rows.Scan(&k, &g); err != nil {
					break
				}
				kg[k] = g
			}
			rows.Close()
			if err == nil {
				err = rows.Err()
			}
			if err == nil && len(kg) == n {
				l := NewLayout(kg)
				if len(l.Groups()) < 2 {
					return nil, fmt.Errorf("avharness: the keys fall into %d group(s): %v", len(l.Groups()), l.Groups())
				}
				return l, nil
			}
		}
		last = err
		time.Sleep(time.Second)
	}
	return nil, fmt.Errorf("avharness: the key layout: %v", last)
}

func (h *Cluster) waitStandbys(t testing.TB) {
	deadline := time.Now().Add(8 * time.Minute)
	for time.Now().Before(deadline) {
		st, b := h.Leader().Do("GET", "/replication/topology", nil, nil)
		if st == 200 {
			groups, _ := b["groups"].([]any)
			ok := len(groups) >= len(h.Nodes)
			for _, g := range groups {
				sbs, _ := g.(map[string]any)["standbys"].([]any)
				n := 0
				for _, s := range sbs {
					if m, _ := s.(map[string]any); m["syncState"] != nil && m["state"] == "running" {
						n++
					}
				}
				ok = ok && n >= 1
			}
			if ok {
				return
			}
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("no streaming standby in every group in time\n%s", h.Dump())
}

// InstancePID is the process id of the postmaster of the node's first instance, 0 when it does not run.
func InstancePID(n *clustertest.Node) int {
	b, err := os.ReadFile(filepath.Join(n.DataDir, "instances", "1", "pgdata", "postmaster.pid"))
	if err != nil {
		return 0
	}
	var pid int
	_, _ = fmt.Sscanf(string(b), "%d", &pid)
	return pid
}

// Available says whether the environment can run a cluster (KINGRESD_BIN and KINGRES_PG_BIN are set).
func Available() bool { return clustertest.Available() && pgtest.Available() }

// ResetTable empties the distributed table and makes every key of the layout available again. A scenario numbers its
// transactions from 1 and the scenarios of a package share one cluster, so rows left by an earlier scenario would be
// read as values no transaction of this one wrote (unknown values, aborted and future reads in the final read), and
// the keys taken by earlier scenarios would run out (a run of three rounds of the tests ended with key errors only).
func (h *Cluster) ResetTable(ctx context.Context) error {
	var last error
	for try := 0; try < 10; try++ {
		if _, err := h.Leader().ServicePG(DB).Exec(ctx, "TRUNCATE public.av_rows"); err != nil {
			last = err
			time.Sleep(time.Second)
			continue
		}
		h.Layout.Reset()
		return nil
	}
	return last
}
