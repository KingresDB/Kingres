// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// What the nemeses can do in this environment (a WSL machine, no root, no changes to the host):
//
//	KillKingresd      kill -9 of kingresd of one node and restart it             works (the instance keeps running)
//	KillInstance      kill -9 of the postmaster of one node's instance           works
//	PauseInstance     SIGSTOP of a node's whole instance, SIGCONT later          works (cuts the data plane of that node)
//	PauseKingresd     SIGSTOP of kingresd                                        works
//	VMPause           PauseInstance, then the wall and boot clocks of the        works with Spec.TimeShim
//	                  instance jump forward by the pause and CLOCK_MONOTONIC
//	                  does not: what a suspended virtual machine does
//	ClockStep         wall clock of one instance steps forward or backward      works with Spec.TimeShim
//	ControlPartition  kingresd's own network faults (internal API blocked)       works; the PostgreSQL sessions between
//	                                                                             nodes are NOT cut (no iptables without root)
//	HoldInDoubt       a distributed transaction is held at a fault point of the  works (kingres_shard.fault_injection)
//	                  commit protocol, for as long as the nemesis lasts
//	KillAtPoint       the origin backend is killed at a fault point              works
//	Failover          kill a node and fail its group over (kingresd)             works with Spec.Standby
//
// Not possible here: an iptables or tc cut between the PostgreSQL ports (needs root), a step of the real host clock
// (needs CAP_SYS_TIME and would move every other process on the machine), a whole-machine freeze.

// SQL-level fault points of the commit protocol (contrib/kingres_shard/src/fault.c), in the order a commit reaches them.
var FaultPoints = []string{"before_prepare", "after_first_prepare", "after_prepare", "after_log", "after_commit", "between_commit_prepared"}

// KillKingresd kills kingresd of node i with SIGKILL and starts it again when healed.
func (c *Cluster) KillKingresd(i int) Nemesis {
	n := c.Nodes[i]
	return &funcNemesis{name: fmt.Sprintf("kill-kingresd-%d", i),
		start: func(context.Context) error { n.Kill(); return nil },
		stop: func(context.Context) error {
			if !n.Running() {
				n.Start()
			}
			return nil
		}}
}

// KillInstance kills the postmaster of node i with SIGKILL; when healed it waits for the instance to come back and,
// if kingresd does not bring it back, restarts kingresd.
func (c *Cluster) KillInstance(i int) Nemesis {
	n := c.Nodes[i]
	return &funcNemesis{name: fmt.Sprintf("kill-instance-%d", i),
		start: func(context.Context) error {
			pid := InstancePID(n)
			if pid == 0 {
				return errors.New("the instance does not run")
			}
			return killProcess(pid)
		},
		stop: func(ctx context.Context) error { return c.reviveInstance(ctx, i) }}
}

// reviveInstance waits for the instance of node i to accept connections; after 40 s it bounces kingresd.
func (c *Cluster) reviveInstance(ctx context.Context, i int) error {
	n := c.Nodes[i]
	bounced := false
	deadline := time.Now().Add(4 * time.Minute)
	start := time.Now()
	for time.Now().Before(deadline) {
		if !n.Running() {
			n.Start()
		}
		if c.ping(ctx, i) == nil {
			return nil
		}
		if !bounced && time.Since(start) > 40*time.Second {
			bounced = true
			n.Kill()
			n.Start()
		}
		if !sleepCtx2(ctx, time.Second) {
			return ctx.Err()
		}
	}
	return fmt.Errorf("the instance of node %d did not come back", i)
}

func sleepCtx2(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// ping connects to node i's instance as the service role.
func (c *Cluster) ping(ctx context.Context, i int) error {
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := c.Store.connect(pctx, i)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	_, err = conn.Exec(pctx, "SELECT 1")
	return err
}

// PauseInstance freezes every process of node i's instance (SIGSTOP) and continues them when healed.
func (c *Cluster) PauseInstance(i int) Nemesis { return c.pauseInstance(i, false) }

// VMPause is PauseInstance that, when healed, also moves the wall clock and the boot clock of the instance forward by
// the time it was frozen and leaves the monotonic clock alone: what a suspended or migrated virtual machine looks
// like to its processes (design 4.1, 9.1). Needs Spec.TimeShim.
func (c *Cluster) VMPause(i int) Nemesis { return c.pauseInstance(i, true) }

func (c *Cluster) pauseInstance(i int, clocks bool) Nemesis {
	n := c.Nodes[i]
	var pids []int
	var since time.Time
	name := fmt.Sprintf("pause-instance-%d", i)
	if clocks {
		name = fmt.Sprintf("vm-pause-%d", i)
	}
	return &funcNemesis{name: name,
		start: func(context.Context) error {
			if clocks && c.shims[i] == nil {
				return errors.New("the cluster was formed without Spec.TimeShim")
			}
			pid := InstancePID(n)
			if pid == 0 {
				return errors.New("the instance does not run")
			}
			// the postmaster first, so that it starts no new backend while the others are stopped
			pids = descendants(pid)
			since = time.Now()
			for _, p := range pids {
				_ = stopProcess(p)
			}
			return nil
		},
		stop: func(context.Context) error {
			d := time.Since(since)
			for _, p := range pids {
				_ = contProcess(p)
			}
			if clocks {
				return c.shims[i].add(d, d, 0)
			}
			return nil
		}}
}

// PauseKingresd freezes kingresd of node i (SIGSTOP).
func (c *Cluster) PauseKingresd(i int) Nemesis {
	n := c.Nodes[i]
	return &funcNemesis{name: fmt.Sprintf("pause-kingresd-%d", i),
		start: func(context.Context) error { n.Pause(); return nil },
		stop:  func(context.Context) error { n.Resume(); return nil }}
}

// ClockStep moves the wall clock of node i's instance by delta (negative: back) and by -delta when healed. Needs Spec.TimeShim.
func (c *Cluster) ClockStep(i int, delta time.Duration) Nemesis {
	return &funcNemesis{name: fmt.Sprintf("clock-step-%d-%s", i, delta),
		start: func(context.Context) error {
			if c.shims[i] == nil {
				return errors.New("the cluster was formed without Spec.TimeShim")
			}
			return c.shims[i].add(delta, 0, 0)
		},
		stop: func(context.Context) error { return c.shims[i].add(-delta, 0, 0) }}
}

// ControlPartition cuts the servers of side from the others at the level of kingresd (its internal API, in both
// directions): leases, catalog pushes and tasks stop crossing. It does not cut the PostgreSQL sessions the nodes
// open to each other (that needs a packet filter, which needs root).
func (c *Cluster) ControlPartition(side ...int) Nemesis {
	return &funcNemesis{name: fmt.Sprintf("control-partition-%v", side),
		start: func(context.Context) error {
			var ns []*clustertest.Node
			for _, i := range side {
				ns = append(ns, c.Nodes[i])
			}
			c.Cluster.Partition(ns...)
			return nil
		},
		stop: func(context.Context) error { c.HealAll(); return nil }}
}

// HoldInDoubt makes the writer process hold each of its distributed transactions at the fault point for as long as
// the nemesis lasts (the backend waits while a gate file exists, 120 s at most); with the point after_commit the
// origin has committed and no COMMIT PREPARED was sent, so the transaction is visible at the origin and prepared (in
// doubt, invisible) at the others: the window in which today's reads fracture. Healing removes the gate and the
// transaction finishes.
func (c *Cluster) HoldInDoubt(process int, point string) Nemesis {
	gate := filepath.Join(c.Root, fmt.Sprintf("gate-%d-%s", process, point))
	return &funcNemesis{name: fmt.Sprintf("hold-%s-p%d", point, process),
		start: func(context.Context) error {
			if err := os.WriteFile(gate, []byte("x"), 0o600); err != nil {
				return err
			}
			c.Store.SetPre(process, fmt.Sprintf("SET kingres_shard.fault_injection = '%s:wait:%s'", point, gate))
			return nil
		},
		stop: func(context.Context) error {
			c.Store.SetPre(process)
			_ = os.Remove(gate)
			_ = os.Remove(gate + ".reached")
			return nil
		}}
}

// KillAtPoint kills the origin backend of the writer process at the fault point (SIGKILL: the postmaster then restarts the
// instance's processes, crash recovery runs, and the prepared transactions are left for kingres_shard's recovery to
// decide). One transaction is killed: the setting is removed as soon as the instance restarted, or after 30 s.
func (c *Cluster) KillAtPoint(process int, point string) Nemesis {
	i := process % len(c.Nodes)
	return &funcNemesis{name: fmt.Sprintf("kill-at-%s-p%d", point, process),
		start: func(ctx context.Context) error {
			before := c.Store.Errors(process)
			c.Store.SetPre(process, fmt.Sprintf("SET kingres_shard.fault_injection = '%s:kill'", point))
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) && ctx.Err() == nil && c.Store.Errors(process) == before {
				time.Sleep(100 * time.Millisecond) // the first write of the process dies at the point
			}
			c.Store.SetPre(process)
			return nil
		},
		stop: func(ctx context.Context) error { c.Store.SetPre(process); return c.reviveInstance(ctx, i) }}
}

// Failover kills node i (kingresd, instance and standbys, as a dead server) and fails its groups over to their standbys
// through kingresd; healed, it starts kingresd of the node again (the old primary comes back fenced). Needs Spec.Standby.
func (c *Cluster) Failover(i int) Nemesis {
	n := c.Nodes[i]
	return &funcNemesis{name: fmt.Sprintf("failover-%d", i),
		start: func(ctx context.Context) error {
			if !c.Spec.Standby {
				return errors.New("the cluster was formed without Spec.Standby")
			}
			n.Kill()
			n.StopInstance()
			n.StopStandbys()
			via := c.Nodes[(i+1)%len(c.Nodes)]
			st, body := via.DoThroughRestart("POST", "/servers/"+n.Host+"/failover", map[string]any{"mode": "hard", "comment": "avharness"}, nil)
			if st != 202 {
				return fmt.Errorf("failover request: %d %v", st, body)
			}
			if got := via.WaitTask(clustertest.TaskID(body), 6*time.Minute); got["state"] != "done" {
				return fmt.Errorf("failover task: %v", got["error"])
			}
			return nil
		},
		stop: func(context.Context) error {
			if !n.Running() {
				n.Start()
			}
			return nil
		}}
}

// Quiesce heals everything the nemeses may have left: kingresd processes running and continued, instances up, faults
// and clock offsets removed, then asks every node's kingres_shard to resolve the prepared transactions it left (the
// recovery of the origin runs on a timer; this makes it run now) and waits until no kingres transaction is prepared.
// It returns what is still prepared when the time is up (an error), which the report should show.
func (c *Cluster) Quiesce(ctx context.Context, within time.Duration) error {
	c.HealAll()
	for i, n := range c.Nodes {
		n.Resume()
		if s := c.shims[i]; s != nil {
			_ = s.set(0, 0, 0)
		}
		if pid := InstancePID(n); pid != 0 {
			for _, p := range descendants(pid) {
				_ = contProcess(p)
			}
		}
		if !n.Running() {
			n.Start()
		}
	}
	deadline := time.Now().Add(within)
	var left []string
	for time.Now().Before(deadline) {
		left = left[:0]
		for i := range c.Nodes {
			if err := c.ping(ctx, i); err != nil {
				left = append(left, fmt.Sprintf("node %d: %v", i, err))
				continue
			}
			conn, err := c.Store.connect(ctx, i)
			if err != nil {
				left = append(left, fmt.Sprintf("node %d: %v", i, err))
				continue
			}
			_, _ = conn.Exec(ctx, "SELECT kingres.recover_prepared_transactions()")
			var n int
			if err := conn.QueryRow(ctx, "SELECT count(*) FROM pg_prepared_xacts").Scan(&n); err != nil {
				left = append(left, fmt.Sprintf("node %d: %v", i, err))
			} else if n > 0 {
				left = append(left, fmt.Sprintf("node %d: %d prepared transactions", i, n))
			}
			_ = conn.Close(ctx)
		}
		if len(left) == 0 {
			return nil
		}
		if !sleepCtx2(ctx, 2*time.Second) {
			return ctx.Err()
		}
	}
	return errors.New("not quiet: " + strings.Join(left, "; "))
}
