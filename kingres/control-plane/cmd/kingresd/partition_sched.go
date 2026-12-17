// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// addPartitionJobs adds the jobs of the time-partitioning scheduler (internal/partsched) to the scheduler of the manager leader: they start the run of each
// policy that is due, and raise the alerts partitionsAheadLow and partitionPolicyFailed.
func addPartitionJobs(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, interval time.Duration, log *slog.Logger) error {
	if o == nil {
		return nil
	}
	ps, err := partsched.New(partsched.Config{
		Backend: ops.PartitionBackend{O: o}, Alerts: sysAlerts{sys: sys}, Interval: interval, AlertEvery: 5 * interval, Log: log.With("component", "partsched"),
	})
	if err != nil {
		return err
	}
	for _, j := range ps.Jobs() {
		if err := sched.Add(j); err != nil {
			return err
		}
	}
	// kingres_timepart is brought to the version of the package on every server of every database (the conversion of the leaves of a distributed table needs it on
	// each server that holds one): every ten intervals of the scheduler, 10 minutes by default, and the first time soon after the leader starts.
	every := 10 * interval
	if every <= 0 {
		every = 10 * time.Minute
	}
	return sched.Add(scheduler.Job{Name: "extension.update", Every: every, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		n, err := o.UpdateTimepart(ctx)
		if err != nil {
			log.Warn("updating kingres_timepart failed", "error", err)
		} else if n > 0 {
			log.Debug("kingres_timepart is at the version of the package", "servers", n)
		}
		// the extensions of KingresDB in the system database: nothing else moves them after an image-only roll (a failover refuses to promote while the version is old)
		su, serr := o.UpdateSystemExtensions(ctx)
		switch {
		case serr != nil:
			log.Warn("updating the extensions of the system database failed", "error", serr)
		case len(su.Updated) > 0:
			log.Info("the extensions of the system database are at the version of the package", "updated", su.Updated)
		case len(su.Waiting) > 0:
			log.Debug("the extensions of the system database wait for the other servers", "waiting", su.Waiting)
		}
		return nil
	}})
}

// sysAlerts keeps the alerts of the partition jobs in the alert table of the system database, as the other jobs of the leader do.
type sysAlerts struct {
	sys func(ctx context.Context, f func(c *pgx.Conn) error) error
}

func (a sysAlerts) Open(ctx context.Context, kinds []string) ([]partsched.OpenAlert, error) {
	var out []partsched.OpenAlert
	err := a.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT kind, subject FROM kingres_cp.alert WHERE cleared_at IS NULL AND kind = ANY($1)`, kinds)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o partsched.OpenAlert
			if err := rows.Scan(&o.Kind, &o.Subject); err != nil {
				return err
			}
			out = append(out, o)
		}
		return rows.Err()
	})
	return out, err
}

// OpenSubjects lists the subjects of the open alerts of a kind, for the tick of the schedules, which clears those whose subject is gone.
func (a sysAlerts) OpenSubjects(ctx context.Context, kind string) ([]string, error) {
	open, err := a.Open(ctx, []string{kind})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(open))
	for _, o := range open {
		out = append(out, o.Subject)
	}
	return out, nil
}

func (a sysAlerts) Raise(ctx context.Context, kind, severity, subject, message string) error {
	return a.sys(ctx, func(c *pgx.Conn) error {
		_, err := c.Exec(ctx, `INSERT INTO kingres_cp.alert (severity, kind, subject, message, raised_at)
			VALUES ($1, $2, $3, $4, now()) ON CONFLICT (kind, subject) WHERE cleared_at IS NULL DO UPDATE SET message = $4, severity = $1`, severity, kind, subject, message)
		return err
	})
}

func (a sysAlerts) Clear(ctx context.Context, kind, subject string) error {
	return a.sys(ctx, func(c *pgx.Conn) error {
		_, err := c.Exec(ctx, `UPDATE kingres_cp.alert SET cleared_at = now() WHERE kind = $1 AND subject = $2 AND cleared_at IS NULL`, kind, subject)
		return err
	})
}

// partitionMetrics writes the counters of the runs of the policies in the Prometheus text format (they count what this server did as the leader).
func partitionMetrics(o *ops.Ops) func(w io.Writer) {
	return func(w io.Writer) {
		runs, bad, failed := o.PartitionMetrics()
		fmt.Fprintf(w, "# HELP kingres_partition_runs_total Runs of time-partitioning policies finished by this server as the leader.\n# TYPE kingres_partition_runs_total counter\nkingres_partition_runs_total %d\n", runs)
		fmt.Fprintf(w, "# HELP kingres_partition_runs_failed_total Runs that ended failed or partial.\n# TYPE kingres_partition_runs_failed_total counter\nkingres_partition_runs_failed_total %d\n", bad)
		fmt.Fprintf(w, "# HELP kingres_partition_actions_failed_total Actions of runs that failed (a lock timeout, a refusal).\n# TYPE kingres_partition_actions_failed_total counter\nkingres_partition_actions_failed_total %d\n", failed)
		if o.WarmMetrics != nil {
			o.WarmMetrics(w)
		}
		if o.LiveMetrics != nil {
			o.LiveMetrics(w)
		}
		if o.CdcMetrics != nil {
			o.CdcMetrics(w)
		}
	}
}

// addPackageAlertJob adds the job that raises and clears the alerts packageSetDiffers, authMethodUnavailable, kerberosKeytabMissing and ldapTlsUnverified (phase 16) to
// the scheduler of the manager leader.
func addPackageAlertJob(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, every time.Duration) error {
	if o == nil {
		return nil
	}
	return sched.Add(scheduler.Job{Name: "package-alerts", Every: every, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		return o.CheckPackageAlerts(ctx, sysAlerts{sys: sys})
	}})
}

// addExtensionAlertJob adds the job that raises and clears the alerts extensionDiffers, extensionUnmanaged and preloadDiffers (phase 15) to the scheduler of the
// manager leader.
func addExtensionAlertJob(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, every time.Duration) error {
	if o == nil {
		return nil
	}
	if err := sched.Add(scheduler.Job{Name: "trusted-owner-alerts", Every: every, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		return o.CheckTrustedOwnerAlerts(ctx, sysAlerts{sys: sys})
	}}); err != nil {
		return err
	}
	return sched.Add(scheduler.Job{Name: "extension-alerts", Every: every, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		return o.CheckExtensionAlerts(ctx, sysAlerts{sys: sys})
	}})
}

// addClosureScanJob adds the job that is the startup scan of the closures of a leader (phase 23, 9.1): a closure whose task ended is put back by a task database.reopen, and
// the alert databaseClosedStale is raised and cleared. It starts at the start of a leader and costs one read of the closure table when no database is closed.
func addClosureScanJob(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, every time.Duration) error {
	if o == nil {
		return nil
	}
	return sched.Add(scheduler.Job{Name: "closure-scan", Every: every, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		return o.CheckClosureAlerts(ctx, sysAlerts{sys: sys})
	}})
}

// addSnapshotJobs adds the two jobs of the snapshots of a database (phase 23, 12.4 and 22): the expiry, which deletes at most one snapshot that an administrator gave a date
// and whose date has passed (and gives way while a layout task, a failover or a closure is unfinished), and the alerts snapshotIncomplete and snapshotExpiring. The expiry
// is the one hourly job of the design; both do nothing when no snapshot has a date or is incomplete.
func addSnapshotJobs(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, every time.Duration) error {
	if o == nil {
		return nil
	}
	if err := sched.Add(scheduler.Job{Name: "snapshot-expiry", Every: every, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		// One snapshot per tick: a database snapshot first, a table snapshot when no database snapshot was due.
		id, err := o.ExpireSnapshots(ctx, time.Now())
		if err != nil || id != 0 {
			return err
		}
		_, err = o.ExpireTableSnapshots(ctx, time.Now())
		return err
	}}); err != nil {
		return err
	}
	return sched.Add(scheduler.Job{Name: "snapshot-alerts", Every: every, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		return o.CheckSnapshotAlerts(ctx, sysAlerts{sys: sys}, time.Now())
	}})
}

// addSecretAlertJobs adds the jobs of the manager leader for the stored LDAP bind password (phase 16): the alert ldapBindSecretStale from the state of every server
// against the record, and the monitor of the names of the login roles that an ldap rule can match (ldapRoleNameUnsafe, every 60 seconds). The leader also keeps the
// alert sink that the tasks of the stored password use for the reminder of a deleted reference or a removed server.
func addSecretAlertJobs(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, every time.Duration) error {
	if o == nil {
		return nil
	}
	o.Alerts = sysAlerts{sys: sys}
	// The shared credential store: the leader brings the servers level and raises the alerts every minute (and at its start), and checks the database roles that can
	// read the files every hour.
	o.SetCredAlerts(sysAlerts{sys: sys})
	if err := sched.Add(scheduler.Job{Name: "credential-store-reconcile", Every: time.Minute, Jitter: 0.1, Run: func(ctx context.Context, term scheduler.Term) error {
		return o.CredReconcile(ctx, int64(term))
	}}); err != nil {
		return err
	}
	if err := sched.Add(scheduler.Job{Name: "credential-store-roles", Every: time.Hour, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		return o.CredCheckRoles(ctx)
	}}); err != nil {
		return err
	}
	if err := sched.Add(scheduler.Job{Name: "ldap-secret-alerts", Every: every, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		return o.CheckSecretAlerts(ctx, sysAlerts{sys: sys})
	}}); err != nil {
		return err
	}
	return sched.Add(scheduler.Job{Name: "ldap-role-names", Every: time.Minute, Jitter: 0.1, Run: func(ctx context.Context, _ scheduler.Term) error {
		return o.CheckLdapRoleNames(ctx, sysAlerts{sys: sys})
	}})
}

// addCloneSweepJob adds the job that drops the private clone databases that a failed clone left on a server that was down (phase 23, design section 31). It runs on the
// manager leader every interval; a group that cannot be asked is skipped, so the first pass after a server answers again is the pass on its return.
func addCloneSweepJob(sched *scheduler.Scheduler, o *ops.Ops, every time.Duration) error {
	if o == nil {
		return nil
	}
	// The groups the sweep skipped and the number of private databases it cannot explain are logged when they change, not at every pass, so that a server
	// that stays down gives one line and not one a minute. The lock covers the moment after a change of leadership when the pass of the old loop can still end
	// while the new loop runs its first pass.
	var mu sync.Mutex
	last := ""
	return sched.Add(scheduler.Job{Name: "clone-leftover-sweep", Every: every, Jitter: 0.1, Run: func(ctx context.Context, term scheduler.Term) error {
		res, err := o.SweepCloneLeftovers(ctx, int64(term))
		if err != nil || o.Log == nil {
			return err
		}
		now := fmt.Sprintf("%v/%d", res.Unreachable, len(res.Unknown))
		mu.Lock()
		changed := now != last
		last = now
		mu.Unlock()
		if changed && (len(res.Unreachable) > 0 || len(res.Unknown) > 0) {
			o.Log.Warn("the clone leftover sweep skipped groups or keeps private databases it cannot explain", "unreachable_groups", res.Unreachable, "unexplained", len(res.Unknown))
		}
		return nil
	}})
}
