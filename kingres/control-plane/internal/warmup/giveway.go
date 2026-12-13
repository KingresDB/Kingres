// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The give-way function of rule 6 (design section 12, "The give-way function"): evaluated before every slice, uncached, by the leader. The part that
// only a server can read (an unfinished bucket move or online table operation of the catalog of kingres_shard, and the replay of a standby that is
// being warmed) is read by the server inside the slice call and comes back as the reason "stop" of the answer.

// DefaultMaxStandbyLagBytes is the lag above which a group gives way when neither limits.maxStandbyLagBytes nor the setting of the rebalance says
// otherwise (64 MiB, the default of rebalance.maxStandbyLagBytes).
const DefaultMaxStandbyLagBytes int64 = 64 << 20

// giveWayKinds are the task kinds whose unfinished task makes warming wait (an unfinished task is pending, running or paused: a paused upgrade leaves
// a mixed cluster, and nothing is warmed in it).
var giveWayKinds = map[string]bool{
	"rebalance": true, "bucket.split": true, "schema.move": true, "schema.distribute": true, "schema.undistribute": true,
	"table.distribute": true, "table.undistribute": true, "table.alter": true, "table.setStorage": true, "table.partition": true,
	"table.export": true, "table.import": true, "database.export": true, "database.import": true, "partition.maintain": true,
	"server.failover": true, "server.add": true, "server.remove": true, "server.leave": true,
	"replication.restorePreferredPrimaries": true, "standby.reconcile": true, "preload.update": true, "config.restart": true,
	"instance.stop": true, "instance.restart": true, "instance.start": true, "wal.move": true, "memory.apply": true,
	"ledger.upgrade": true,
	// Phase 19: a mixed cluster is never warmed (the kind is in the contract since 0.39.0).
	"cluster.upgrade": true,
	// Phase 24: the steps of a live transfer read and write the groups and a foreign server; the failover-slot task restarts WAL receivers. Nothing is warmed meanwhile.
	"transfer.out.prepare": true, "transfer.out.cutover": true, "transfer.out.finish": true, "transfer.abandon": true, "transfer.failoverslots.apply": true,
	"cluster.upgrade.image": true,
	// Phase 23: a closure stops the clients of a database and a copy reads all of it; a snapshot delete and a table snapshot are heavy file and row work on the same disks
	// (design section 24: every kind of the phase is listed). A clone from a snapshot is the kind database.clone.
	"database.clone": true, "database.reopen": true, "database.snapshot.create": true, "database.snapshot.delete": true, "database.snapshot.revert": true,
	"table.snapshot.create": true, "table.snapshot.delete": true, "table.snapshot.revert": true,
	// Phase 22: a restore that puts data into the cluster, replaces an instance or the whole cluster, or rolls one back, changes what the buffers should hold
	// and competes for the same I/O; warming waits for it (the restore of an instance or a cluster also stops instances).
	"backup.restore.table": true, "backup.restore.database": true, "backup.restore.instance": true, "backup.restore.cluster": true,
	"backup.restore.rollback": true,
}

// notMatterKinds are the kinds that are known not to matter to warming. Every kind of the contract is in this list or in giveWayKinds; the test of
// rule 6 (TestEveryTaskKindIsPlaced) fails when a kind is registered that is in neither, which is the intent: whoever adds a kind decides.
var notMatterKinds = map[string]bool{
	"cluster.init": true, "cluster.join": true, "database.create": true, "database.update": true, "database.drop": true,
	"ledger.verify": true, "networkAccess.apply": true, "replicate.apply": true, "certificate.renew": true, "certificate.revoke": true,
	"config.apply": true, "ledger.key.create": true, "ledger.key.rotate": true, "ledger.key.retire": true, "ledger.key.revoke": true,
	"ledger.key.distribute": true, "ledger.bundle.create": true, "ledger.epoch.start": true, "database.approximateAggregates": true,
	"archive.validate": true, "extension.install": true, "extension.update": true, "extension.remove": true, "preload.check": true, "secret.rekey": true,
	"memory.run": true, "warmup.install": true,
	// Phase 19: the fetch of a release only fills the store and has every server verify the files; it installs nothing.
	"upgrade.fetch": true,
	// Phase 24: the preflight only reads.
	"transfer.preflight": true,
	// Phase 25: the applier of a mirror is write load that warming does not wait for, and the other steps of the tasks only read or touch a guard (design section 22).
	"cdc.preflight": true, "cdc.prepare": true, "cdc.snapshot.table": true, "cdc.stop": true, "cdc.guard.repair": true, "cdc.resumeAfterRestore": true, "cdc.release": true,
	"cdc.abandon": true, "cdc.cutover.plan": true, "cdc.cutover": true, "cdc.cutover.cancel": true, "cdc.finish": true,
	// Phase 16: the stored LDAP bind password is a small file on each server and a rewrite of pg_hba.conf; it touches no instance and no buffer.
	"ldapSecret.stage": true, "ldapSecret.activate": true, "ldapSecret.delete": true,
	// Issue 59: the adoption of a database registers a row of the control plane and reads the servers; it moves no data and restarts no instance.
	"database.adopt": true,
	// Phase 22: the kinds below read the cluster or write the repository and the catalogue of backups; none of them stops an instance or changes a table.
	// The restore point holds writes for a moment and the verification restores into a scratch instance of its own.
	"backup.run": true, "backup.expire": true, "backup.repository.probe": true, "backup.verify": true, "backup.restorepoint": true,
	"backup.catalog.rebuild": true, "backup.enable": true, "backup.disable": true, "backup.restore.cleanup": true,
	"backup.repository.credentials": true,
	// Phase 8 (contract 0.51.0): a change of the atomic visibility mode of a database is a catalog and setting change on the nodes; it moves no buffer and restarts no instance.
	"atomicVisibility.setMode": true,
}

// futureKinds are the kinds that giveWayKinds names before the contract has them.
var futureKinds = map[string]bool{}

// GiveWayKinds returns the kinds that make warming wait.
func GiveWayKinds() []string { return keysOf(giveWayKinds) }

// NotMatterKinds returns the kinds that are known not to matter.
func NotMatterKinds() []string { return keysOf(notMatterKinds) }

// FutureKinds returns the kinds that may be named before the contract has them.
func FutureKinds() []string { return keysOf(futureKinds) }

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TaskRef is an unfinished task as the give-way function reads it.
type TaskRef struct {
	Kind        string
	SubjectType string
	SubjectID   string
}

// Covers says whether the task is in the way of an instance: a task of an instance covers that instance, a task of a server covers the instances of the
// server, and every other kind is cluster-wide (the rule fails closed: a task whose scope is not read exactly is taken for cluster-wide).
func (t TaskRef) Covers(serverID string, instanceID int) bool {
	switch t.SubjectType {
	case "instance":
		return t.SubjectID == strconv.Itoa(instanceID)
	case "server":
		return t.SubjectID == serverID
	case "walmove":
		return t.SubjectID == serverID
	}
	return true
}

// UnfinishedGiveWayTasks reads the unfinished tasks of the kinds that make warming wait, in one indexed read of the system database.
func (c *Core) UnfinishedGiveWayTasks(ctx context.Context) ([]TaskRef, error) {
	var out []TaskRef
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT kind, subject_type, subject_id FROM kingres_cp.task WHERE state IN ('pending', 'running', 'paused') AND kind = ANY ($1::text[]) ORDER BY id`, GiveWayKinds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t TaskRef
			if err := rows.Scan(&t.Kind, &t.SubjectType, &t.SubjectID); err != nil {
				return err
			}
			out = append(out, t)
		}
		return rows.Err()
	})
	return out, err
}

// RebalanceLagLimit reads rebalance.maxStandbyLagBytes, which limits.maxStandbyLagBytes follows when it is null; the default when it is not set.
func (c *Core) RebalanceLagLimit(ctx context.Context) (int64, error) {
	limit := DefaultMaxStandbyLagBytes
	err := c.Run(ctx, func(tx pgx.Tx) error {
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = 'rebalance.maxStandbyLagBytes'`).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var f float64
		if json.Unmarshal(raw, &f) == nil && f >= 0 {
			limit = int64(f)
		}
		return nil
	})
	return limit, err
}

// RunPausedFlag reads the manual pause of a run; a run that does not exist reads as finished (finished true).
func (c *Core) RunPausedFlag(ctx context.Context, runID int64) (paused, finished bool, err error) {
	err = c.Run(ctx, func(tx pgx.Tx) error {
		var state string
		e := tx.QueryRow(ctx, `SELECT paused, state FROM kingres_cp.warm_run WHERE id = $1`, runID).Scan(&paused, &state)
		if errors.Is(e, pgx.ErrNoRows) {
			finished = true
			return nil
		}
		finished = state != "pending" && state != "running" && state != "paused"
		return e
	})
	return paused, finished, err
}

// Member is one instance of the replication topology, as the give-way function needs it.
type Member struct {
	ServerID   string
	InstanceID int
	Group      int
	Role       string
	Running    bool
	// LagBytes is the lag of a standby behind its primary; nil when it is not known.
	LagBytes *int64
}

// Topology reads the members of the replication topology (the leader's view; the monitor's sample of the lag is up to one sampling period old).
type Topology func(ctx context.Context) ([]Member, error)

// Target is what is about to be warmed.
type Target struct {
	ServerID   string
	InstanceID int
	Group      int
	Role       string
	// RunID is the manual run (0 for a pass of the keeper).
	RunID int64
	// Part is the part that works: PartManual for a run, PartKeeper for a pass.
	Part Part
	// Force skips the hours window (and, in the keeper, the hysteresis); never a safety rule.
	Force bool
}

// Decision is the answer of the give-way function.
type Decision struct {
	// Proceed says that a slice may be sent.
	Proceed bool
	// Cancel says that the work ends for good (a switch is off, the run is finished): the run ends canceled with Reason as its detail.
	Cancel bool
	// Reason is a fixed key with its argument, the "waiting reason" that the page shows.
	Reason string
	// Settings are the settings that the decision was made with (read fresh; the defaults when they could not be read), for the limits of the next slice.
	Settings Settings
}

// Reasons of the give-way function (fixed keys; the argument follows a colon).
const (
	ReasonSwitchedOff       = "switchedOff"
	ReasonUnreadable        = "settingsUnreadable"
	ReasonPausedAll         = "pausedForAllWarming"
	ReasonRunPaused         = "runPaused"
	ReasonRunFinished       = "runFinished"
	ReasonRunWorks          = "runWorks"
	ReasonOutsideHours      = "outsideTheHours"
	ReasonTask              = "task"
	ReasonTasksUnreadable   = "tasksUnreadable"
	ReasonStandbyLag        = "standbyLag"
	ReasonStandbyLagUnknown = "standbyLagUnknown"
	ReasonGroupUnavailable  = "groupUnavailable"
	ReasonTopologyUnknown   = "topologyUnknown"
)

// GiveWayer evaluates rule 6 for the leader.
type GiveWayer struct {
	Core *Core
	// Topology is the replication topology; nil leaves the lag and the failover out (the tests of the other reasons).
	Topology Topology
	Now      func() time.Time
}

func (g *GiveWayer) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// HoursOpen says whether the time is inside the hours of the settings (an empty list is always open; a window that cannot be read never contains).
func (s Settings) HoursOpen(t time.Time) bool {
	if len(s.Limits.Hours) == 0 {
		return true
	}
	for _, w := range s.Limits.Hours {
		if w.Contains(t) {
			return true
		}
	}
	return false
}

// Contains reports whether t is inside the window (from later than to wraps over midnight).
func (w Window) Contains(t time.Time) bool {
	loc := time.UTC
	if w.TimeZone != "" {
		l, err := time.LoadLocation(w.TimeZone)
		if err != nil {
			return false
		}
		loc = l
	}
	from, ok1 := minutesOf(w.From)
	to, ok2 := minutesOf(w.To)
	if !ok1 || !ok2 {
		return false
	}
	lt := t.In(loc)
	now := lt.Hour()*60 + lt.Minute()
	switch {
	case from == to:
		return true
	case from < to:
		return now >= from && now < to
	default:
		return now >= from || now < to
	}
}

func minutesOf(s string) (int, bool) {
	var h, m int
	if n, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || n != 2 || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func wait(reason string) Decision { return Decision{Reason: reason} }

// Check returns the first reason to give way for the target, or Proceed. Every read is fresh; a read that fails is a reason to give way (fail closed),
// except that the switch read, which says nothing was started or stopped, is a wait too (rule 1: unreadable is not off).
func (g *GiveWayer) Check(ctx context.Context, t Target) Decision {
	st, s, _ := g.Core.Reader.Check(ctx, t.Part)
	d := g.decide(ctx, t, st, s)
	d.Settings = s
	return d
}

func (g *GiveWayer) decide(ctx context.Context, t Target, st State, s Settings) Decision {
	// 1. The switch, the pause of all warming.
	switch st {
	case Off:
		return Decision{Cancel: true, Reason: ReasonSwitchedOff}
	case Unreadable:
		return wait(ReasonUnreadable)
	}
	if s.Paused(g.now()) {
		return wait(ReasonPausedAll)
	}
	// 2. The manual pause, or the end of the run.
	if t.RunID != 0 {
		paused, finished, err := g.Core.RunPausedFlag(ctx, t.RunID)
		if err != nil {
			return wait(ReasonUnreadable)
		}
		if finished {
			return Decision{Cancel: true, Reason: ReasonRunFinished}
		}
		if paused {
			return wait(ReasonRunPaused)
		}
	}
	// 2b. O6: a manual run that works on the instance ends the pass of the keeper at its next slice (the pass keeps its cursor).
	if t.Part == PartKeeper && t.RunID == 0 {
		works, err := g.Core.RunWorksOn(ctx, t.ServerID, t.InstanceID)
		if err != nil {
			return wait(ReasonUnreadable)
		}
		if works {
			return Decision{Cancel: true, Reason: ReasonRunWorks}
		}
	}
	// 3. The hours window.
	if !t.Force && !s.HoursOpen(g.now()) {
		return wait(ReasonOutsideHours)
	}
	// 4. An unfinished task of a kind in giveWayKinds that covers the instance.
	tasks, err := g.Core.UnfinishedGiveWayTasks(ctx)
	if err != nil {
		return wait(ReasonTasksUnreadable)
	}
	for _, x := range tasks {
		if x.Covers(t.ServerID, t.InstanceID) {
			return wait(ReasonTask + ":" + x.Kind)
		}
	}
	// 5 is read by the server inside the slice (the catalog of kingres_shard). 6 and 7 follow.
	if g.Topology == nil {
		return Decision{Proceed: true}
	}
	members, err := g.Topology(ctx)
	if err != nil {
		return wait(ReasonTopologyUnknown)
	}
	limit := DefaultMaxStandbyLagBytes
	if s.Limits.MaxStandbyLagBytes != nil {
		limit = *s.Limits.MaxStandbyLagBytes
	} else if l, err := g.Core.RebalanceLagLimit(ctx); err == nil {
		limit = l
	}
	return groupDecision(members, t, limit)
}

// groupDecision is reasons 6 and 7 of the design: a standby of the group lags by more than the limit (a lag that cannot be read counts as lagging, so a
// group whose only standby is down is not warmed), or the group has no running primary (a failover is under way).
func groupDecision(members []Member, t Target, limit int64) Decision {
	var primary int
	for _, m := range members {
		if m.Group != t.Group {
			continue
		}
		if m.Role == "primary" && m.Running {
			primary++
		}
		if m.Role == "standby" {
			switch {
			case !m.Running || m.LagBytes == nil:
				return wait(ReasonStandbyLagUnknown)
			case *m.LagBytes > limit:
				return wait(ReasonStandbyLag + ":" + strconv.FormatInt(*m.LagBytes, 10))
			}
		}
	}
	found := false
	for _, m := range members {
		if sameInstance(m, t) {
			found = true
			if !m.Running {
				return wait(ReasonGroupUnavailable)
			}
		}
	}
	if !found {
		// An instance that the topology does not list yet (a copy that is being made): not warmed until it is listed.
		return wait(ReasonGroupUnavailable)
	}
	if primary == 0 {
		return wait(ReasonGroupUnavailable)
	}
	return Decision{Proceed: true}
}

// ReasonName is the fixed key of a reason without its argument.
func ReasonName(reason string) string {
	if i := strings.IndexByte(reason, ':'); i >= 0 {
		return reason[:i]
	}
	return reason
}

// sameInstance says whether the member of the topology is the instance that is about to be warmed. The topology names an instance by its number in the catalog of the cluster
// (the pg_dist node), and the server that is asked to warm it names it by the number of the instance on that server (1 for its own primary, 100 and more for a standby it
// hosts): the two numbers are not the same, so they are not compared (0.4.0 compared them: every instance but the primary of the first server was "not listed", every
// run waited for ever with the reason groupUnavailable and the keeper never looked at a table). A server runs at most one primary and at most one standby of a group, so the
// server, the group and the role name the instance.
func sameInstance(m Member, t Target) bool {
	return m.ServerID == t.ServerID && m.Group == t.Group && m.Role == t.Role
}
