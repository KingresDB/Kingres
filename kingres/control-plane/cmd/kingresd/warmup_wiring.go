// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// wireWarmup connects Warm-up (phase 20) to the scheduler of the manager leader. A write of the settings reconciles the gated jobs on the
// leader that stored it, and tells the servers to end the slices that run when a part that works was switched off or the pause of all warming began.
// Two jobs are gated: the keeper (dormant while the master switch and the keeper switch do not both read on) and the one that ends a run whose pause
// lasted too long (dormant while no run is paused).
func wireWarmup(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, log *slog.Logger) error {
	keeper := &warmup.KeeperEngine{Core: o.Warmup(), Inspect: o.WarmupInspector(), Super: o.WarmSupervisor(), Alerts: warmAlerts{sysAlerts{sys: sys}}, Expire: o.ExpireWarmupRuns,
		Log: func(msg string, kv ...any) { log.Warn(msg, kv...) }}
	keeper.Audit = func(ctx context.Context, action string, details map[string]any) {
		if o.Audit != nil {
			o.Audit(ctx, audit.Event{Actor: "system", Source: "system", Action: action, ResourceType: "warmup", ResourceID: "keeper", Outcome: audit.OutcomeSuccess, Details: details})
		}
	}
	o.WarmKeeperPreempt = keeper.Preempt
	o.WarmMetrics = keeper.Metrics.WriteText
	o.OnWarmupChange = func(ctx context.Context, before, after warmup.Settings) {
		log.Info("the settings of Warm-up changed", "generation", after.Generation, "enabled", after.Enabled)
		if warmup.StopNeeded(before, after, time.Now()) {
			o.WarmupStopAll(ctx)
		}
		if !after.PartEnabled(warmup.PartKeeper) {
			keeper.CloseAlerts(ctx) // a part that is switched off closes its alerts (the pause of all warming does not)
		}
		sched.Reconcile(ctx)
	}
	o.OnWarmupRunChange = sched.Reconcile
	// The term hook of a WAL move (design section 9, point 2): a move that paused because the poll loop took its task or because its server did not
	// answer is resumed, with no click, once its server answers; a move that waits for an operator is left alone. It is not gated by a switch (it only
	// finishes what an administrator started) and its ten seconds are the retry of a resume that the poll loop took again. It is a job of the leader's
	// scheduler, so it runs from the start of every term and ends with it.
	if err := sched.Add(scheduler.Job{Name: "walmove.resume", Every: 10 * time.Second, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error { return o.ResumeWalMoves(ctx) }}); err != nil {
		return err
	}
	// The keeper is a gated job: dormant while the master switch and the keeper switch do not both read on (no goroutine, no timer, no pass).
	// Its period is the default of keeper.probeSeconds: the scheduler fixes it when a loop starts, and a change of the setting reaches it through
	// the Reconcile of the write.
	if err := sched.Add(keeper.Job(o.Warmup().Reader, 30*time.Second, sched.Reconcile)); err != nil {
		return err
	}
	// A paused run ends canceled after limits.maxPauseMinutes: the job exists only while a run is paused (the gate reads the system database; a gate
	// that cannot be read starts it).
	return sched.Add(scheduler.Job{
		Name: "warmup.runs", Every: time.Minute, Jitter: 0.1,
		Gate: o.HasPausedWarmupRun,
		Run: func(ctx context.Context, _ scheduler.Term) error {
			if err := o.ExpireWarmupRuns(ctx); err != nil {
				return err
			}
			sched.Reconcile(ctx)
			return nil
		},
	})
}

// warmTopology reads the replication topology of the store as the give-way function needs it: every member with its group, role, whether it runs, and
// the lag of a standby in bytes.
func warmTopology(st store.Store) warmup.Topology {
	return func(ctx context.Context) ([]warmup.Member, error) {
		topo, err := st.ReplicationTopology(ctx)
		if err != nil {
			return nil, err
		}
		var out []warmup.Member
		for _, g := range topo.Groups {
			if g.Primary != nil {
				out = append(out, warmup.Member{ServerID: g.Primary.ServerID, InstanceID: int(g.Primary.InstanceID), Group: int(g.ID), Role: "primary", Running: g.Primary.State == ops.StateRunning})
			}
			for _, m := range g.Standbys {
				out = append(out, warmup.Member{ServerID: m.ServerID, InstanceID: int(m.InstanceID), Group: int(g.ID), Role: "standby", Running: m.State == ops.StateRunning, LagBytes: m.LagBytes})
			}
		}
		return out, nil
	}
}

// warmAlerts adapts the alert table of the leader to the sink of the keeper.
type warmAlerts struct{ sysAlerts }

func (a warmAlerts) Open(ctx context.Context, kinds []string) ([]warmup.OpenAlert, error) {
	open, err := a.sysAlerts.Open(ctx, kinds)
	if err != nil {
		return nil, err
	}
	out := make([]warmup.OpenAlert, len(open))
	for i, o := range open {
		out[i] = warmup.OpenAlert{Kind: o.Kind, Subject: o.Subject}
	}
	return out, nil
}
