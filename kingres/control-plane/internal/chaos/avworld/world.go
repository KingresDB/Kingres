// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/avharness"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// World forms the cluster of the phase 8 harness for a chaos run: one server
// and one group per entry of WorldSpec.Groups, each group with a synchronous
// standby, the database "av" with the tables of the workloads.
type World struct {
	// Log receives the progress lines of the forming (the standard error of
	// the command in practice); nil is silent.
	Log func(string)
	// TinyDir is the tiny file system of design 5.3 rule 9 that holds the
	// data of one instance (N7); empty when it could not be mounted.
	TinyDir string
	// Sampler builds the watcher input for the budget root; nil is the real one
	// (NewSampler). A cluster test on a machine without the budget file system
	// passes a healthy fake.
	Sampler func(root string) bench.Sampler
	// Smoke tells SmokeSystems where the bench scripts are.
	Smoke SmokeConfig
}

var _ chaos.World = (*World)(nil)

func (w *World) logf(f string, a ...any) {
	if w.Log != nil {
		w.Log(fmt.Sprintf(f, a...))
	}
}

// Start forms the cluster. It needs KINGRESD_BIN and KINGRES_PG_BIN, and the
// environment of the budget file system (the command checked it).
func (w *World) Start(ctx context.Context, spec chaos.WorldSpec) (chaos.Live, error) {
	if !avharness.Available() {
		return nil, errors.New("KINGRESD_BIN and KINGRES_PG_BIN are not set: the cluster cannot be formed")
	}
	if spec.Groups < 2 {
		return nil, errors.New("a cluster of the harness has at least two groups (a transaction across groups needs two)")
	}
	t := newTB(fmt.Sprintf("chaos-%d-%d", spec.Major, spec.Seed), func(s string) { w.logf("cluster: %s", s) })
	var c *avharness.Cluster
	if err := guard(func() {
		c = avharness.Form(t, avharness.Spec{Nodes: spec.Groups, Standby: true})
		// The harness forms the database without the ledger; the chaos run
		// needs kingres.ledger_enable on the nodes, so the ledger is turned on
		// the way an operator would (optIn, which cannot be turned off).
		leader := c.Leader()
		st, body := leader.Do("PATCH", "/databases/"+avharness.DB, map[string]any{"ledger": map[string]any{"mode": "optIn"}}, nil)
		switch st {
		case 200: // done in the request
		case 202:
			leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
		default:
			t.Fatalf("turning the ledger on: status %d: %v", st, body)
		}
	}); err != nil {
		t.runCleanups()
		return nil, fmt.Errorf("forming the cluster: %w", err)
	}
	l := &live{w: w, t: t, c: c, root: spec.Root}
	if err := l.setup(ctx); err != nil {
		_ = l.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return l, nil
}

type live struct {
	w   *World
	t   *tb
	c   *avharness.Cluster
	pw  []string
	env *Env
	st  *Store
	nem map[chaos.NemesisID]chaos.Nemesis
	spl bench.Sampler

	stopMon context.CancelFunc
	monDone chan struct{}
	closed  sync.Once
	probes  []chaos.ProbeTarget
	root    string
	regDial chaos.Dialer
}

func (l *live) setup(ctx context.Context) error {
	c := l.c
	for _, n := range c.Nodes {
		b, err := os.ReadFile(filepath.Join(n.DataDir, "service-credentials"))
		if err != nil {
			return fmt.Errorf("service credentials of node %d: %w", n.Index, err)
		}
		l.pw = append(l.pw, strings.TrimSpace(string(b)))
	}
	open := func(ctx context.Context, i int) (DB, error) {
		cn, err := connect(ctx, c.Nodes[i].PGPort, l.pw[i], avharness.DB)
		if err != nil {
			return nil, err
		}
		return &pgDB{cn}, nil
	}
	// the tables, distributed through the product's own REST API
	leader := c.Leader()
	db, err := open(ctx, 0)
	if err != nil {
		return fmt.Errorf("the leader's entry point: %w", err)
	}
	for _, s := range SetupSQL {
		if err := db.Exec(ctx, s.DDL); err != nil {
			db.Close()
			return fmt.Errorf("%s: %w", s.DDL, err)
		}
	}
	db.Close()
	for _, s := range SetupSQL {
		st, body := leader.Do("PUT", "/databases/"+avharness.DB+"/schemas/public/tables/"+s.Table+"/distribution", map[string]any{"method": "hash", "distributionColumn": s.Column}, nil)
		if st != 202 {
			return fmt.Errorf("distributing %s: status %d: %v", s.Table, st, body)
		}
		if got := leader.WaitTask(clustertest.TaskID(body), 5*time.Minute); got["state"] != "done" {
			return fmt.Errorf("distributing %s: %v", s.Table, got)
		}
	}
	for i := range c.Nodes {
		d, err := open(ctx, i)
		if err != nil {
			return err
		}
		// the ledger extension is installed on the other servers by the product a
		// little after the leader answered; wait for it (then install it here if it
		// does not come).
		for waited := 0; waited < 90; waited++ {
			n, err := d.Ints(ctx, "SELECT count(*) FROM pg_extension WHERE extname = 'kingres_ledger'")
			if err == nil && len(n) == 1 && n[0] == 1 {
				break
			}
			if waited == 89 {
				_ = d.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS kingres_ledger")
				break
			}
			select {
			case <-ctx.Done():
				d.Close()
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		for _, q := range NodeSQL {
			// A connection that closes while the cluster settles (a busy machine) is
			// opened again and the statement repeated; "already exists" then means
			// that the first try got through.
			var err error
			for try := 0; try < 5; try++ {
				if err = d.Exec(ctx, q); err == nil || (try > 0 && strings.Contains(err.Error(), "already exists")) {
					err = nil
					break
				}
				d.Close()
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(2 * time.Second):
				}
				var oerr error
				if d, oerr = open(ctx, i); oerr != nil {
					return fmt.Errorf("node %d: %s: %w (then %v)", i, q, err, oerr)
				}
			}
			if err != nil {
				d.Close()
				return fmt.Errorf("node %d: %s: %w", i, q, err)
			}
		}
		d.Close()
	}

	hosts := make([]string, len(c.Nodes))
	rest := make([]RestNode, len(c.Nodes))
	sess := make([]*Session, len(c.Nodes))
	for i, n := range c.Nodes {
		sess[i] = &Session{N: n, SetToken: func(t string) { n.Token = t }}
		hosts[i], rest[i] = n.Host, sess[i]
	}
	feed := &RestFeed{Nodes: rest, Hosts: hosts, Durability: "sync", Phase: func(ctx context.Context) (string, error) {
		d, err := open(ctx, 0)
		if err != nil {
			return "", err
		}
		defer d.Close()
		pd := d.(*pgDB)
		var ph string
		err = pd.c.QueryRow(ctx, "SELECT coalesce((SELECT phase FROM kingres.bucket_move ORDER BY move_id DESC LIMIT 1), '')").Scan(&ph)
		return ph, err
	}}
	l.env = NewEnv(feed, EnvConfig{Start: time.Now(), ExpectStandbys: 1, Report: func(why string) { l.w.logf("%s", why) }})
	l.env.Poll(ctx)
	mctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	l.stopMon, l.monDone = cancel, make(chan struct{})
	go func() { defer close(l.monDone); l.env.Run(mctx) }()

	l.st = NewStore(StoreConfig{Nodes: len(c.Nodes), Open: open, Keys: c.Layout, DB: avharness.DB,
		Admin: func() Admin {
			for i, n := range c.Nodes {
				if n.Running() {
					if st, _ := sess[i].Do("GET", "/cluster", nil, nil); st == 200 {
						return sess[i]
					}
				}
			}
			return nil
		},
		OpenAt: func(ctx context.Context, hp string) (DB, error) {
			port, err := portOf(hp)
			if err != nil {
				return nil, err
			}
			node := l.nodeOfPort(port)
			if node < 0 {
				return nil, fmt.Errorf("no instance at %s", hp)
			}
			cn, err := connect(ctx, port, l.pw[node], avharness.DB)
			if err != nil {
				return nil, err
			}
			return &pgDB{cn}, nil
		},
		Primaries: func() []string {
			var out []string
			for _, g := range l.env.Snapshot().Groups {
				if g.Primary != nil && g.Primary.Running {
					out = append(out, fmt.Sprintf("127.0.0.1:%d", g.Primary.Port))
				}
			}
			return out
		}})
	if err := l.st.Setup(ctx); err != nil {
		return fmt.Errorf("the opening state of the accounts: %w", err)
	}

	snap := l.env.Snapshot()
	for i, g := range groupsOrdered(snap) {
		ms := append([]Member(nil), g.Standbys...)
		if g.Primary != nil {
			ms = append(ms, *g.Primary)
		}
		for _, m := range ms {
			l.probes = append(l.probes, chaos.ProbeTarget{Host: fmt.Sprintf("127.0.0.1:%d", m.Port), Group: i})
		}
	}
	ports := make([]int, len(c.Nodes))
	for i, n := range c.Nodes {
		ports[i] = n.PGPort
	}
	l.regDial = regDialer(ports, l.pw, avharness.DB)
	l.nem = Nemeses(c, Config{Nodes: len(c.Nodes), DataDir: func(i int) string { return c.Nodes[i].DataDir },
		SetClockOffset: func(i int, ms int64) {
			if err := guard(func() { c.Nodes[i].SetFaults(fault.Spec{ClockOffsetMs: ms}) }); err != nil {
				l.w.logf("clock offset of node %d: %v", i, err)
			}
		}, TinyDir: l.w.TinyDir, PGBinDir: pgtest.BinDir()})
	return nil
}

// nodeOfPort finds the node that runs the instance at the port.
func (l *live) nodeOfPort(port int) int {
	for i, n := range l.c.Nodes {
		if n.PGPort == port {
			return i
		}
	}
	for _, g := range l.env.Snapshot().Groups {
		ms := append([]Member(nil), g.Standbys...)
		if g.Primary != nil {
			ms = append(ms, *g.Primary)
		}
		for _, m := range ms {
			if m.Port == port {
				return m.Node
			}
		}
	}
	return -1
}

func (l *live) Env() chaos.Env                             { return l.env }
func (l *live) Nemeses() map[chaos.NemesisID]chaos.Nemesis { return l.nem }
func (l *live) Dialer() chaos.Dialer                       { return l.regDial }
func (l *live) Store() chaos.Store                         { return l.st }
func (l *live) Probes() []chaos.ProbeTarget                { return l.probes }
func (l *live) Topology() []chaos.Record                   { return l.env.Topology() }
func (l *live) Sampler() bench.Sampler {
	if l.spl == nil {
		if l.w.Sampler != nil {
			l.spl = l.w.Sampler(l.root)
		} else {
			l.spl = NewSampler(SamplerPaths{Root: l.root})
		}
	}
	return l.spl
}

// Settle runs after the last fault is healed: it makes the harness's own
// quiescence (faults removed, processes continued, instances up, prepared
// transactions resolved), waits for a stable cluster, and reads what C1 and C2
// compare: the state of every primary and its prepared transactions.
func (l *live) Settle(ctx context.Context) ([]chaos.Record, error) {
	var qerr error
	if err := guard(func() { qerr = l.c.Quiesce(ctx, 5*time.Minute) }); err != nil {
		qerr = err
	}
	stable := false
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if o := l.env.Observe(); o.Stable {
			stable = true
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	at := l.env.NowMs()
	out := []chaos.Record{chaos.MakeObs(chaos.ObsQuiescence, at, chaos.QuiescenceObs{Reached: qerr == nil && stable}),
		chaos.MakeObs(chaos.ObsPlan, at, chaos.PlanObs{})}
	var errs []error
	if qerr != nil {
		errs = append(errs, fmt.Errorf("quiescence: %w", qerr))
	}
	if !stable {
		errs = append(errs, errors.New("the cluster did not become stable"))
	}
	for _, g := range l.env.Snapshot().Groups {
		if g.Primary == nil || !g.Primary.Running {
			continue
		}
		inst := fmt.Sprintf("127.0.0.1:%d", g.Primary.Port)
		cn, err := connect(ctx, g.Primary.Port, l.pw[g.Primary.Node], avharness.DB)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", inst, err))
			continue
		}
		var prepared int
		var hash string
		e1 := cn.QueryRow(ctx, "SELECT count(*) FROM pg_prepared_xacts").Scan(&prepared)
		e2 := cn.QueryRow(ctx, "SELECT coalesce(md5(string_agg(table_name::text || ':' || bucket || ':' || group_id, ',' ORDER BY table_name::text, bucket)), '') FROM kingres.buckets").Scan(&hash)
		_ = cn.Close(context.Background())
		if err := errors.Join(e1, e2); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", inst, err))
			continue
		}
		var mapVersion int64
		if st, body := l.c.Nodes[g.Primary.Node].Do("GET", "/cluster", nil, nil); st == 200 {
			f, _ := body["mapVersion"].(float64)
			mapVersion = int64(f)
		}
		out = append(out, chaos.MakeObs(chaos.ObsPrepared, at, chaos.PreparedObs{Instance: inst, Count: prepared}),
			chaos.MakeObs(chaos.ObsQuiescent, at, chaos.QuiescentObs{Instance: inst, MapVersion: mapVersion, PlacementHash: hash}))
	}
	return out, errors.Join(errs...)
}

// Close stops the monitor and the cluster and removes its directories.
func (l *live) Close(ctx context.Context) error {
	l.closed.Do(func() {
		if l.stopMon != nil {
			l.stopMon()
			<-l.monDone
		}
		l.t.runCleanups()
	})
	return nil
}

// ReadsTheMachine says that the watcher of this world reads the real machine
// (/proc and statfs), so the self-test also runs its outside_write mutant.
func (w *World) ReadsTheMachine() bool { return true }
