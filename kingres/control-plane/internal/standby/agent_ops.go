// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/serverinfo"
)

// ErrConflict means the directory of the standby's group on this server holds
// another standby.
var ErrConflict = errors.New("standby: this server already runs another standby of the group")

// Create makes the standby of e on this server, or finishes making it: the
// physical slot is created on the primary first (so the primary keeps the WAL the
// copy needs), then pg_basebackup copies the primary over the replication
// connection, then the instance is started in recovery. Every part checks what
// exists, so a task step that runs again after an interruption continues; a base
// backup that did not finish (no metadata file) is thrown away and made again.
func (a *Agent) Create(ctx context.Context, e Entry) (CreateResponse, error) {
	if err := validEntry(e); err != nil {
		return CreateResponse{}, err
	}
	a.opMu.Lock()
	defer a.opMu.Unlock()
	if slices.ContainsFunc(a.formerPrimaries(ctx), func(f FormerPrimary) bool { return f.Group == e.Group }) {
		return CreateResponse{}, ErrFormerPrimaryHere
	}
	return a.createLocked(ctx, e)
}

func (a *Agent) createLocked(ctx context.Context, e Entry) (res CreateResponse, err error) {
	var replaced *instance.ManagedSettings
	if err := a.firstInstance(); err != nil {
		return CreateResponse{}, err
	}
	id := a.dirFor(e, false)
	if id != cluster.NodeID && !a.mgr().Exists(id) && a.firstInstanceStandbyOf(e.Group) {
		// The first instance is a standby of this group already: it is used, not left behind next to a second copy. The
		// answer names it, and the leader stores it in the record.
		id = cluster.NodeID
	}
	defer func() {
		if err == nil && id == cluster.NodeID {
			res.InstanceID = id
		}
	}()
	if a.mgr().Exists(id) {
		m, merr := a.metaOf(id)
		// The record of an earlier standby of this group in the first instance is over: the directory is taken for the new one.
		if merr == nil && m.ID != e.ID && !(id == cluster.NodeID && a.firstInstanceStandbyOf(e.Group)) {
			return CreateResponse{}, ErrConflict
		}
		// A rebuild call that failed leaves the record "rebuilding" and the next step is a create: see rebuildWith.
		if a.stuckForGood(ctx, id, e) {
			return a.copyAgain(ctx, id, e, false)
		}
		switch {
		case merr == nil && m.ID == e.ID && a.cutOffCopy(id):
			// A rebuild in place that did not finish: it is finished, the directory is not started as it is.
			return a.rebuildFormerLocked(ctx, id, e, 0, false, true)
		case merr == nil && m.ID == e.ID && m.Generation >= e.Generation:
			// The first instance can have been promoted since: it keeps the metadata of a standby and is none.
			if id == cluster.NodeID {
				if err := a.provedStandby(ctx, id, false); err != nil {
					return CreateResponse{}, err
				}
			}
			return a.startExisting(ctx, id, m)
		case merr == nil && instance.IsStandbyDirID(id):
			// A rebuild was asked for (the generation grew) and did not happen: it is done now. The data as they are
			// must not be reported as the new standby.
			if err := a.removeLocked(ctx, e); err != nil {
				return CreateResponse{}, err
			}
		case !instance.IsStandbyDirID(id):
			// The first instance of a server cannot be made again, so it is never removed: it is copied in place.
			if err := a.standbyOfGroup(ctx, id, e); err != nil {
				return CreateResponse{}, err
			}
			return a.rebuildFormerLocked(ctx, id, e, 0, false, true)
		default:
			// Not a complete standby: remove it (the slot stays, it is reused below) when it is an unfinished copy by the
			// positive mark of InitStandby (F2-08) or a standby proved by its role file and standby.signal (FO-04); anything else stays.
			if err := a.provedStandby(ctx, id, a.mgr().CopyUnfinished(id)); err != nil {
				return CreateResponse{}, err
			}
			// The instance that is made again keeps its own memory fields (phase 20, design 13.3): its share, profile and staged record.
			if o, err := a.mgr().Settings(id); err == nil {
				replaced = &o
			}
			if err := a.mgr().Remove(ctx, id); err != nil {
				return CreateResponse{}, fmt.Errorf("standby: removing an unfinished copy: %w", err)
			}
		}
	} else if !instance.IsStandbyDirID(id) {
		return CreateResponse{}, fmt.Errorf("%w (instance %d)", ErrNoFirstInstance, id)
	} else if err := a.removeHalfMade(id); err != nil {
		return CreateResponse{}, err
	}
	if a.CreateDelay != nil {
		if d := a.CreateDelay(); d > 0 { // tests only (fault-dir): the copy begins late, so that the standby stays "creating" for a known time
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return CreateResponse{}, ctx.Err()
			}
		}
	}
	slot := SlotName(e.ID)
	if err := a.refuseMovingSource(ctx, e); err != nil {
		return CreateResponse{}, err
	}
	if err := a.ensureSlot(ctx, e, slot); err != nil {
		return CreateResponse{}, err
	}
	conninfo, err := a.Svc.ReplicationConninfo(e.PrimaryServer, e.PrimaryPort, AppName(e.ID), "")

	if err != nil {
		return CreateResponse{}, fmt.Errorf("standby: building the replication connection: %w", err)
	}
	base, err := a.mgr().Settings(a.Svc.AccessSourceID())
	if err != nil {
		return CreateResponse{}, fmt.Errorf("standby: reading the settings of the primary instance: %w", err)
	}
	trust, err := a.mgr().Trust(a.Svc.AccessSourceID())
	if err != nil {
		return CreateResponse{}, fmt.Errorf("standby: reading the trust of the primary instance: %w", err)
	}
	// The memory of the new instance (phase 20): the copy of the own instance's settings would copy its whole quota, and its staged record, which
	// nobody applied to this instance; on a server the phase has touched the new instance gets a share the calculator accepts.
	s := base.ForNewInstance(replaced, a.newInstanceShare(ctx, id, replaced))
	s.Port = 0 // chosen after the copy (StandbySpec.PickPort)
	s.Extra = maps.Clone(s.Extra)
	if s.Extra == nil {
		s.Extra = map[string]string{}
	}
	// The standby's own synchronous_standby_names is the primary's business; a copy of it
	// would only matter after a promotion, which sets its own.
	delete(s.Extra, "synchronous_standby_names")
	s.Extra["hot_standby"] = "on"
	s.Extra["primary_conninfo"] = conninfo
	s.Extra["primary_slot_name"] = slot
	if err := a.mgr().InitStandby(ctx, instance.StandbySpec{ID: id, Settings: s, Trust: trust, Conninfo: conninfo, Slot: slot, PickPort: a.freePort, Point: a.CopyPoint}); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: creating the standby of group %d: %w", e.Group, err)
	}
	if _, err := a.syncAccess(ctx, id); err != nil {
		_ = a.mgr().Remove(ctx, id)
		return CreateResponse{}, fmt.Errorf("standby: writing the access rules of the standby: %w", err)
	}
	mk, merr := a.mgr().Managed(id)
	if merr != nil {
		_ = a.mgr().Remove(ctx, id)
		return CreateResponse{}, fmt.Errorf("standby: reading the port of the standby: %w", merr)
	}
	e.Port = mk.Port
	if err := a.writeMeta(id, e); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: recording the standby: %w", err)
	}
	// The copy is complete: the mark InitStandby wrote first goes last (F2-08).
	if err := a.mgr().ClearCopyUnfinished(id); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: clearing the mark of an unfinished copy: %w", err)
	}
	return a.startExisting(ctx, id, e)
}

// startExisting starts the standby instance and waits for it to accept connections.
func (a *Agent) startExisting(ctx context.Context, id int, e Entry) (CreateResponse, error) {
	if _, err := a.mgr().Managed(id); err != nil {
		return CreateResponse{}, err
	}
	// Without its slot on the primary the standby cannot stream, and a rewound one never becomes consistent: a slot that is gone since the earlier call is
	// made again. If the WAL that the standby needs is gone as well, that is found by lostItsWAL.
	if err := a.slotOnPrimary(ctx, e, SlotName(e.ID)); err != nil {
		a.Log.Warn("standby: the slot of a standby could not be checked on its primary", "group", e.Group, "standby", e.ID, "error", err)
	}
	if err := a.startStandbyInstance(ctx, id, e); err != nil {
		return CreateResponse{}, fmt.Errorf("standby: starting the standby instance: %w", err)
	}
	// A postmaster that runs already counts as started, also when it never became consistent (the start of an earlier
	// call ran out of time): such a standby is not reported as made.
	if a.notConsistent(ctx, id) {
		return CreateResponse{}, fmt.Errorf("%w: instance %d of shard group %d runs and does not accept connections yet", ErrStandbyNotConsistent, id, e.Group)
	}
	mk, err := a.mgr().Managed(id) // after the start: it may have chosen another port
	if err != nil {
		return CreateResponse{}, err
	}
	a.audit(ctx, "standbyInstanceStarted", strconv.FormatInt(e.ID, 10), audit.OutcomeSuccess, map[string]any{"group": e.Group, "server": a.Self, "phase": "created"})
	return CreateResponse{Port: mk.Port}, nil
}

// ensureSlot creates the physical slot of the standby on its primary unless it
// exists; it reserves WAL at once so that the base backup can never miss any.
// MovingSourceSQL counts, on a primary, the old pg_wal directories that a move of its WAL keeps in its data directory until its cleanup.
const MovingSourceSQL = `SELECT count(*)::int FROM pg_catalog.pg_ls_dir('.') AS d(name) WHERE d.name LIKE 'pg\_wal.kingres-moved-%'`

// refuseMovingSource refuses a base backup from a primary whose WAL is being moved (phase 20, design section 17): until its move has cleaned up, its data
// directory holds the old pg_wal as pg_wal.kingres-moved-<task>, which pg_basebackup would copy whole. The creation is repeated by the reconcile loop when the
// move has ended. A primary that cannot be asked is not refused here: the copy itself fails if it cannot be reached.
func (a *Agent) refuseMovingSource(ctx context.Context, e Entry) error {
	if a.MovingSource != nil {
		return a.MovingSource(ctx, e)
	}
	c, err := a.Svc.RemoteConn(ctx, e.PrimaryServer, e.PrimaryPort, "postgres")
	if err != nil {
		if rejectedReason(err) != "" {
			return connectError(e, err) // a refusal is named here, with its advice, not left to the base backup to fail without a cause
		}
		return nil
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var n int
	if err := c.QueryRow(ctx, MovingSourceSQL).Scan(&n); err != nil || n == 0 {
		return nil
	}
	return fmt.Errorf("%w: the primary of group %d is moving its WAL, so no base backup is taken from it until the move has ended", instance.ErrWalMoveInProgress, e.Group)
}

func (a *Agent) ensureSlot(ctx context.Context, e Entry, slot string) error {
	c, err := a.Svc.RemoteConn(ctx, e.PrimaryServer, e.PrimaryPort, "postgres")
	if err != nil {
		return connectError(e, err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	_, err = c.Exec(ctx, `SELECT pg_create_physical_replication_slot($1, true)
		WHERE NOT EXISTS (SELECT 1 FROM pg_replication_slots WHERE slot_name = $1)`, slot)
	if err != nil {
		return errors.New("standby: creating the replication slot on the primary failed")
	}
	return nil
}

// dropSlot drops the slot of a standby on its primary, ending the walsender that
// still uses it; a slot that does not exist is fine.
func (a *Agent) dropSlot(ctx context.Context, c *pgx.Conn, slot string) error {
	_, err := c.Exec(ctx, `SELECT pg_terminate_backend(active_pid) FROM pg_replication_slots WHERE slot_name = $1 AND active_pid IS NOT NULL`, slot)
	if err != nil {
		return err
	}
	for i := 0; i < 20; i++ {
		_, err = c.Exec(ctx, `SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = $1`, slot)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return err
}

// Remove stops and deletes the standby instance of e and drops its slot on the
// primary (best effort: the primary's own supervision also drops slots of
// standbys that are not in the plan any more). A standby that does not exist is
// removed already.
func (a *Agent) Remove(ctx context.Context, e Entry) error {
	if err := validEntry(e); err != nil {
		return err
	}
	a.opMu.Lock()
	defer a.opMu.Unlock()
	return a.removeLocked(ctx, e)
}

func (a *Agent) removeLocked(ctx context.Context, e Entry) error {
	id := a.dirFor(e, false)
	if a.mgr().Exists(id) && !instance.IsStandbyDirID(id) {
		// The first instance of the server is never deleted, and it is left as it is: its catalog copy is what the
		// server reads the leader from, so it goes on following its primary. It goes when the server is removed, and the
		// leader asks for this only then, so the call never fails and never holds up the other work of the leader.
		a.Log.Warn("standby: the standby is in the first instance of this server, which is kept", "standby", e.ID, "group", e.Group)
		return nil
	} else if a.mgr().Exists(id) {
		m, merr := a.metaOf(id)
		if merr == nil && m.ID != e.ID {
			return ErrConflict // the directory holds another standby: not this one's to remove
		}
		// Only an instance proved to be a standby is deleted (FO-04): a promoted standby whose role file is not
		// written yet, or is broken, is a primary with its data.
		if err := a.provedStandby(ctx, id, a.mgr().CopyUnfinished(id)); err != nil {
			return err
		}
		if err := a.mgr().Remove(ctx, id); err != nil {
			return fmt.Errorf("standby: removing the instance: %w", err)
		}
	}
	if c, err := a.Svc.RemoteConn(ctx, e.PrimaryServer, e.PrimaryPort, "postgres"); err == nil {
		if err := a.dropSlot(ctx, c, SlotName(e.ID)); err != nil {
			a.Log.Warn("standby: dropping the slot failed; the primary drops it later", "standby", e.ID, "error", err)
		}
		_ = c.Close(context.WithoutCancel(ctx))
	}
	a.audit(ctx, "standbyInstanceRemoved", strconv.FormatInt(e.ID, 10), audit.OutcomeSuccess, map[string]any{"group": e.Group, "server": a.Self})
	return nil
}

// Rebuild makes the standby again. A standby whose history may have left the
// primary's (diverged) is first tried with pg_rewind, which copies only what
// differs; when that is not possible, and for a standby that fell behind its slot,
// the instance is deleted, the slot made again and a new base backup taken.
func (a *Agent) Rebuild(ctx context.Context, e Entry, diverged bool) (CreateResponse, error) {
	return a.rebuild(ctx, e, diverged, 0)
}

// rebuild is Rebuild with the catalog term the leader asks under: the old primary of a group is rebuilt only when the
// term is newer than the one its role file was written under (oldprimary.go).
func (a *Agent) rebuild(ctx context.Context, e Entry, diverged bool, term int64) (CreateResponse, error) {
	return a.rebuildWith(ctx, e, diverged, term, false)
}

// rebuildWith is rebuild with the fact that the leader read from the failover: the rebuild belongs to a planned switchover that proved the new primary to hold the shutdown
// checkpoint of the old one (switchoverProved). It is false for every other rebuild, and then the old primary is never started without pg_rewind.
func (a *Agent) rebuildWith(ctx context.Context, e Entry, diverged bool, term int64, switchoverProved bool) (CreateResponse, error) {
	if err := validEntry(e); err != nil {
		return CreateResponse{}, err
	}
	a.opMu.Lock()
	defer a.opMu.Unlock()
	id := a.dirFor(e, diverged)
	if a.mgr().Exists(id) && e.Generation > 0 && !a.cutOffCopy(id) {
		// ST-03: the call is repeated when its answer was lost. A standby that is of the generation asked for was
		// rebuilt by the first execution: a second one is a no-op (it only makes sure the instance runs).
		if m, err := a.metaOf(id); err == nil && m.ID == e.ID && m.Generation >= e.Generation {
			if !a.stuckForGood(ctx, id, e) {
				res, err := a.startExisting(ctx, id, m)
				if err == nil && id == cluster.NodeID {
					res.InstanceID = id // the answer of the first call was lost or never came: the record may not know the directory
				}
				return res, err
			}
		}
	}
	if a.mgr().Exists(id) && a.stuckForGood(ctx, id, e) {
		return a.copyAgain(ctx, id, e, diverged)
	}
	if a.mgr().Exists(id) {
		// The old primary of the group is a primary on disk: it is rebuilt only when it is proved to be one (a role file
		// that says primary of this group, stopped, not held by a lease of this server, marked, a newer term).
		former, err := a.enterFormer(ctx, id, e, term)
		if err != nil {
			return CreateResponse{}, err
		}
		if former {
			// A standby that is only behind (diverged=false) is copied: pg_rewind cannot bring back what its slot lost.
			return a.rebuildFormerLocked(ctx, id, e, term, switchoverProved, !diverged && !instance.IsStandbyDirID(id))
		}
		if err := a.provedStandby(ctx, id, a.mgr().CopyUnfinished(id)); err != nil {
			return CreateResponse{}, err
		}
	}
	if diverged && a.mgr().Exists(id) {
		// A standby that is ahead of its new primary or on another timeline: the same steps as the old primary, with
		// the proof of a standby (the role file and the recovery or standby.signal).
		return a.rebuildFormerLocked(ctx, id, e, term, false, false)
	}
	if a.mgr().Exists(id) && !instance.IsStandbyDirID(id) {
		// The first instance of the server: removed, it could not be made again, so it is copied in place.
		return a.rebuildFormerLocked(ctx, id, e, term, false, true)
	}
	// Nothing is deleted when the standby could not be made again afterwards.
	if err := a.firstInstance(); err != nil {
		return CreateResponse{}, err
	}
	if err := a.removeLocked(ctx, e); err != nil {
		return CreateResponse{}, err
	}
	res, err := a.createLocked(ctx, e)
	if err != nil {
		return res, err
	}
	a.audit(ctx, "standbyInstanceRebuilt", strconv.FormatInt(e.ID, 10), audit.OutcomeSuccess, map[string]any{"group": e.Group, "server": a.Self, "method": "base backup"})
	return res, nil
}

// ErrStandbyNotConsistent means that a standby instance runs and has not reached a consistent state.
var ErrStandbyNotConsistent = errors.New("standby: the standby is not consistent")

// sqlstateCannotConnectNow is what a server in recovery answers before it is consistent.
const sqlstateCannotConnectNow = "57P03"

// notConsistent says whether the running instance of directory id refuses connections because it is not consistent.
// Any other failure to ask it says nothing.
func (a *Agent) notConsistent(ctx context.Context, id int) bool {
	_, err := a.askRecovery(ctx, id)
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == sqlstateCannotConnectNow
}

// stuckForGood says whether directory id holds this standby, runs without being consistent and can never become so.
func (a *Agent) stuckForGood(ctx context.Context, id int, e Entry) bool {
	if m, err := a.metaOf(id); err != nil || m.ID != e.ID || a.cutOffCopy(id) {
		return false
	}
	return a.notConsistent(ctx, id) && a.lostItsWAL(ctx, id, e)
}

// lostItsWAL says whether the recovery of the standby of directory id can never get past a hole in the WAL: the first
// segment from where the recovery starts that its own pg_wal does not hold is one that its primary has removed (after a
// failover the new primary recycles the segment of the fork at its first checkpoints, and no slot keeps it for a server
// that was down). A healthy standby that replays its own WAL after a crash is not consistent either, and its primary has
// usually removed the segment the replay starts from: that alone proves nothing. Anything that cannot be read or asked
// means "not proved", and nothing is done.
func (a *Agent) lostItsWAL(ctx context.Context, id int, e Entry) bool {
	missing, err := a.firstSegmentNotHeld(ctx, id)
	if err != nil {
		a.Log.Warn("standby: reading the WAL of a standby that is not consistent", "group", e.Group, "error", err)
		return false
	}
	gone, err := a.primaryRemoved(ctx, e, missing)
	if err != nil {
		a.Log.Warn("standby: asking the primary for the WAL of a standby that is not consistent", "group", e.Group, "error", err)
		return false
	}
	if gone {
		a.Log.Warn("standby: neither the standby nor its primary holds a WAL segment that the recovery needs", "group", e.Group, "standby", e.ID, "segment", missing)
	}
	return gone
}

// firstSegmentNotHeld is the first segment (the last 16 characters of the file name) from the start of the recovery of
// directory id that its pg_wal does not hold.
func (a *Agent) firstSegmentNotHeld(ctx context.Context, id int) (string, error) {
	data, err := a.mgr().DataDir(id)
	if err != nil {
		return "", err
	}
	cd, err := a.mgr().ControlData(ctx, id)
	if err != nil {
		return "", err
	}
	start := cd["Latest checkpoint's REDO WAL file"]
	// While there is a backup_label the recovery starts where it says: pg_rewind leaves the control file of the source,
	// whose checkpoint is newer.
	label, err := os.ReadFile(filepath.Join(data, "backup_label")) //nolint:gosec // fixed name below the manager root
	switch {
	case err == nil:
		// START WAL LOCATION: 0/B004180 (file 00000001000000000000000B)
		first, _, _ := strings.Cut(string(label), "\n")
		_, file, ok := strings.Cut(first, "(file ")
		if !ok || !strings.HasPrefix(first, "START WAL LOCATION:") {
			return "", errors.New("standby: backup_label does not name its first WAL file")
		}
		start = strings.TrimSuffix(strings.TrimSpace(file), ")")
	case !errors.Is(err, os.ErrNotExist):
		return "", err
	}
	size, err := strconv.ParseUint(cd["Bytes per WAL segment"], 10, 64)
	if err != nil {
		return "", fmt.Errorf("standby: the size of a WAL segment: %w", err)
	}
	page, err := strconv.ParseUint(cd["WAL block size"], 10, 64)
	if err != nil {
		return "", fmt.Errorf("standby: the size of a WAL page: %w", err)
	}
	return firstMissingSegment(filepath.Join(data, "pg_wal"), start, size, page)
}

// firstMissingSegment walks from the segment of the file start through the files of walDir to the first segment that is
// not there. A file counts when its timeline is the one that the newest history file of walDir gives for the end of the
// segment, or a later one: the older file of a segment in which the timeline changed ends where it changed. It must also
// hold the WAL of the whole segment (segmentWritten): a recycled file has the name of a segment and none of its WAL.
func firstMissingSegment(walDir, start string, size, page uint64) (string, error) {
	if size < 1<<20 || size > 1<<30 || size&(size-1) != 0 || page < 1<<10 || page > 1<<16 || page&(page-1) != 0 || len(start) != 24 {
		return "", fmt.Errorf("standby: no WAL position: file %q, segment size %d, page size %d", start, size, page)
	}
	perLog := uint64(1<<32) / size
	number := func(name string) (uint64, error) {
		hi, err := strconv.ParseUint(name[8:16], 16, 32)
		if err != nil {
			return 0, err
		}
		lo, err := strconv.ParseUint(name[16:24], 16, 32)
		return hi*perLog + lo, err
	}
	n, err := number(start)
	if err != nil {
		return "", fmt.Errorf("standby: the WAL file name %q: %w", start, err)
	}
	entries, err := os.ReadDir(walDir)
	if err != nil {
		return "", err
	}
	held := map[uint64]uint64{} // segment number: the latest timeline of a file of it
	newest := ""
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".history") {
			newest = max(newest, name) // the timeline in the name is of fixed width
			continue
		}
		if len(name) != 24 {
			continue
		}
		tli, terr := strconv.ParseUint(name[:8], 16, 32)
		at, serr := number(name)
		if terr != nil || serr != nil {
			continue
		}
		held[at] = max(held[at], tli)
	}
	type change struct{ tli, at uint64 }
	var changes []change
	last := uint64(1)
	if newest != "" {
		if last, err = strconv.ParseUint(strings.TrimSuffix(newest, ".history"), 16, 32); err != nil {
			return "", fmt.Errorf("standby: the history file %q: %w", newest, err)
		}
		b, err := os.ReadFile(filepath.Join(walDir, newest)) //nolint:gosec // a name read from the directory
		if err != nil {
			return "", err
		}
		for line := range strings.Lines(string(b)) {
			f := strings.Fields(line)
			if len(f) < 2 || strings.HasPrefix(f[0], "#") {
				continue
			}
			tli, terr := strconv.ParseUint(f[0], 10, 32)
			hi, lo, ok := strings.Cut(f[1], "/")
			h, herr := strconv.ParseUint(hi, 16, 32)
			l, lerr := strconv.ParseUint(lo, 16, 32)
			if terr != nil || !ok || herr != nil || lerr != nil {
				return "", fmt.Errorf("standby: the history file %q has a line that cannot be read", newest)
			}
			changes = append(changes, change{tli, h<<32 | l})
		}
	}
	for ; ; n++ {
		need := last
		for _, c := range changes {
			if c.at >= (n+1)*size {
				need = c.tli
				break
			}
		}
		segment := fmt.Sprintf("%08X%08X", n/perLog, n%perLog)
		tli, ok := held[n]
		if !ok || tli < need {
			return segment, nil
		}
		// The recovery reads the file of the newest timeline.
		written, err := segmentWritten(filepath.Join(walDir, fmt.Sprintf("%08X", tli)+segment), n*size, size, page)
		if err != nil {
			return "", err
		}
		if !written {
			return segment, nil
		}
	}
}

// primaryRemoved says whether the primary no longer holds the segment (the last 16 characters of the file name) on any
// timeline, and has written past it: a segment that is not written yet is not lost. A server that is in recovery proves
// nothing (a test sets Agent.PrimaryRemoved or Agent.PrimaryConn).
func (a *Agent) primaryRemoved(ctx context.Context, e Entry, segment string) (bool, error) {
	if a.PrimaryRemoved != nil {
		return a.PrimaryRemoved(ctx, e, segment)
	}
	dial := a.PrimaryConn
	if dial == nil {
		dial = func(ctx context.Context, e Entry) (*pgx.Conn, error) {
			return a.Svc.RemoteConn(ctx, e.PrimaryServer, e.PrimaryPort, "postgres")
		}
	}
	c, err := dial(ctx, e)
	if err != nil {
		return false, connectError(e, err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var gone bool
	err = c.QueryRow(ctx, `SELECT CASE WHEN pg_catalog.pg_is_in_recovery() THEN false ELSE
		NOT EXISTS (SELECT 1 FROM pg_catalog.pg_ls_waldir() WHERE length(name) = 24 AND substr(name, 9) = $1::text)
		AND $1::text COLLATE "C" < substr(pg_catalog.pg_walfile_name(pg_catalog.pg_current_wal_lsn()), 9) END`, segment).Scan(&gone)
	return gone, err
}

// copyAgain replaces the data of a standby that lost the WAL it needs by a new base backup, inside a rebuild that the
// leader asked for. Only a directory that is proved by its files to be a standby of the group is touched: the role file
// says so and standby.signal is there (the instance cannot be asked), and the primary is another server.
func (a *Agent) copyAgain(ctx context.Context, id int, e Entry, diverged bool) (CreateResponse, error) {
	r, exists, err := a.mgr().RoleOf(id)
	if err != nil || !exists || !r.IsStandby() || r.Group != e.Group || e.PrimaryServer == a.Self {
		return CreateResponse{}, fmt.Errorf("%w: instance %d is not proved to be a standby of shard group %d", ErrNotProvedStandby, id, e.Group)
	}
	data, err := a.mgr().DataDir(id)
	if err != nil {
		return CreateResponse{}, err
	}
	if _, err := os.Stat(filepath.Join(data, "standby.signal")); err != nil {
		return CreateResponse{}, fmt.Errorf("%w: instance %d has no standby.signal", ErrNotProvedStandby, id)
	}
	a.Log.Warn("standby: the primary no longer holds the WAL this standby needs to become consistent; its data are copied again", "group", e.Group, "standby", e.ID, "instance", id)
	res, err := a.rebuildFormerLocked(ctx, id, e, 0, false, true)
	if err == nil && diverged {
		res.OldPrimary = &OldPrimaryInfo{Method: "baseBackup", Message: "The new primary no longer held the WAL the rewound instance needed, so its data were copied again by a new base backup."}
	}
	return res, err
}

// superviseStandbys keeps the standby instances of this server running and in
// step with the instance of the primary: pg_hba.conf and pg_ident.conf are copied
// from it when they differ (network rules and the certificate map change under
// the instance), and a changed certificate, CA or revocation list makes a running
// standby reload (it connects to its primary with the certificate files). A
// create, remove or rebuild in progress is left alone.
func (a *Agent) superviseStandbys(ctx context.Context) {
	if !a.opMu.TryLock() {
		return
	}
	defer a.opMu.Unlock()
	reload := a.certificatesChanged()
	plan := a.local.snapshot()
	in := map[int64]bool{}
	for _, p := range plan.Standbys {
		in[p.ID] = true
	}
	for _, lsb := range a.localStandbys() {
		e, id := lsb.Entry, lsb.Dir
		// A standby whose WAL is being moved is the move's: it is not started, reloaded or removed here (the guard would refuse it, and the move starts
		// it itself). It is looked at again at the next round.
		if a.mgr().UnderMove(id) {
			a.Log.Debug("standby: a standby instance is under a move of its WAL and is left to it", "standby", e.ID, "group", e.Group)
			continue
		}
		// A standby the list does not name was removed while this server could not be
		// reached (or by an administrator's task that this server missed): it goes.
		if plan.Version > 0 && !in[e.ID] && instance.IsStandbyDirID(id) {
			if err := a.removeLocked(ctx, e); err != nil {
				a.Log.Warn("standby: removing a standby that is not in the list", "standby", e.ID, "error", err)
			}
			continue
		}
		// Running or not, the port in the meta file is the port of the instance.
		if ne, merr := a.reconcileMetaPort(id, e); merr != nil {
			a.Log.Warn("standby: recording the port of a standby", "group", e.Group, "error", merr)
		} else {
			e = ne
		}
		up, err := a.mgr().Running(ctx, id)
		if err != nil {
			continue
		}
		if !up {
			if a.mgr().HeldStopped(id) {
				continue // an operator stopped it on purpose: it stays stopped until startThisServerInstance
			}
			if err := a.startStandbyInstance(ctx, id, e); err != nil {
				a.Log.Warn("standby: starting a standby instance", "group", e.Group, "error", err)
			}
			continue
		}
		changed, err := a.syncAccess(ctx, id)
		if err != nil {
			a.Log.Warn("standby: copying the access rules", "group", e.Group, "error", err)
		}
		if changed {
			continue // the standby was reloaded
		}
		if reload {
			if err := a.mgr().Reload(ctx, id); err != nil {
				a.Log.Warn("standby: reloading a standby instance", "group", e.Group, "error", err)
			}
		}
	}
}

// syncAccess brings the network rules of a standby in line with this server's
// primary instance (instance.Manager.SyncAccess).
func (a *Agent) syncAccess(ctx context.Context, id int) (bool, error) {
	u, err := user.Current()
	if err != nil {
		return false, err
	}
	return a.mgr().SyncAccess(ctx, a.Svc.AccessSourceID(), id, u.Username)
}

// certificatesChanged reports whether the certificate, CA or CRL file of this
// server changed since the last look (the first look only records them).
func (a *Agent) certificatesChanged() bool {
	changed := false
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, f := range []string{pki.ServerCertFile, pki.CACertFile, pki.CRLFile} {
		st, err := os.Stat(a.Svc.PKIFile(f))
		if err != nil {
			continue
		}
		cur := fileStamp{st.ModTime(), st.Size()}
		if old, ok := a.access[f]; ok && old != cur {
			changed = true
		}
		a.access[f] = cur
	}
	return changed
}

// Status is the answer of GET /standby/status.
func (a *Agent) Status(ctx context.Context) Status {
	st := Status{Server: a.Self, PlanVersion: a.local.snapshot().Version, Standbys: []LocalStatus{}}
	if !a.Svc.Enabled() {
		return st
	}
	for _, lsb := range a.localStandbys() {
		e, id := lsb.Entry, lsb.Dir
		ls := LocalStatus{ID: e.ID, Group: e.Group, Port: e.Port, Generation: e.Generation}
		ls.Running, _ = a.mgr().Running(ctx, id)
		if ls.Running {
			a.readReceiver(ctx, id, &ls)
		}
		st.Standbys = append(st.Standbys, ls)
	}
	a.mu.Lock()
	st.Rounds = a.rounds
	for _, g := range a.primaryGroups() {
		st.Primaries = append(st.Primaries, *a.primaries[g])
	}
	if len(st.Primaries) > 0 {
		p := st.Primaries[0]
		st.Primary = &p
	}
	a.mu.Unlock()
	st.FormerPrimaries = a.formerPrimaries(ctx)
	return st
}

// readReceiver reads the walreceiver state of a running standby.
func (a *Agent) readReceiver(ctx context.Context, id int, ls *LocalStatus) {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	c, err := a.Svc.ServiceConnAt(cctx, id, ls.Port, "postgres")
	if err != nil {
		return
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var status string
	var lag *int64
	if err := c.QueryRow(cctx, `SELECT coalesce((SELECT status FROM pg_stat_wal_receiver LIMIT 1), 'stopped'),
		pg_wal_lsn_diff(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn())::bigint`).Scan(&status, &lag); err != nil {
		return
	}
	ls.Receiving, ls.ReplayLagBytes = status, lag
}

// ErrNotProvedStandby means that an instance directory is not proved to be a standby, so it is neither deleted nor
// rebuilt (FO-04): a promoted standby whose role file is not written yet, or is broken, would be deleted with its data.
var ErrNotProvedStandby = errors.New("standby: the instance is not proved to be a standby")

// provedStandby returns nil only when the instance of directory id is proved to be a standby by more than the
// default of its id: the role file exists, is valid and says standby, AND the instance is in recovery when it runs
// (pg_is_in_recovery), or carries standby.signal when it does not. An absent or broken file is never a licence.
// unfinished is for the directory of a copy that was never completed (it has no standby meta file): a missing role
// file and a missing standby.signal are then expected, but a role file that says primary or is broken, and a running
// instance that is not in recovery, still refuse.
func (a *Agent) provedStandby(ctx context.Context, id int, unfinished bool) error {
	r, exists, err := a.mgr().RoleOf(id)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotProvedStandby, err)
	}
	if unfinished && !exists {
		exists, r = true, instance.Role{Role: instance.RoleStandby} // a half-made copy: no role file yet
	}
	if !exists || !r.IsStandby() {
		return fmt.Errorf("%w: its role file does not say standby", ErrNotProvedStandby)
	}
	up, err := a.mgr().RunningOrUnfinishedCopy(ctx, id)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotProvedStandby, err)
	}
	if !up && unfinished {
		return nil // a half-made copy that does not run (no standby.signal yet) is thrown away
	}
	if !up {
		data, err := a.mgr().DataDir(id)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNotProvedStandby, err)
		}
		if _, err := os.Stat(filepath.Join(data, "standby.signal")); err != nil {
			return fmt.Errorf("%w: it is stopped and has no standby.signal", ErrNotProvedStandby)
		}
		return nil
	}
	inRecovery, err := a.askRecovery(ctx, id)
	if err != nil {
		return fmt.Errorf("%w: it runs and cannot be asked: %w", ErrNotProvedStandby, err)
	}
	if !inRecovery {
		return fmt.Errorf("%w: it is not in recovery", ErrNotProvedStandby)
	}
	return nil
}

// askRecovery asks the running instance of directory id whether it is in recovery (a test sets Agent.AskRecovery).
func (a *Agent) askRecovery(ctx context.Context, id int) (bool, error) {
	if a.AskRecovery != nil {
		return a.AskRecovery(ctx, id)
	}
	mk, err := a.mgr().Managed(id)
	if err != nil {
		return false, err
	}
	c, err := a.Svc.ServiceConnAt(ctx, id, mk.Port, "postgres")
	if err != nil {
		return false, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var inRecovery bool
	if err := c.QueryRow(ctx, "SELECT pg_catalog.pg_is_in_recovery()").Scan(&inRecovery); err != nil {
		return false, err
	}
	return inRecovery, nil
}

// LockLifecycle takes the lock of the agent's create, remove and rebuild for the caller: the promotion of a standby runs
// under it, so that the proof that a directory is a standby and its removal (or the promotion that makes it a primary)
// are never interleaved (F2-08). It waits until ctx ends.
func (a *Agent) LockLifecycle(ctx context.Context) (unlock func(), err error) {
	for !a.opMu.TryLock() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return a.opMu.Unlock, nil
}

// startStandbyInstance starts the standby instance of directory id. A standby that has never run and whose port could
// not be bound (another program took it) is given another port once by the instance manager; the standby's meta file
// is written with the port the instance has afterwards, whether or not the start worked, before anything reports it.
func (a *Agent) startStandbyInstance(ctx context.Context, id int, e Entry) error {
	err := a.mgr().StartStandby(ctx, id, a.freePort)
	// The marker has the port the instance has: the meta file follows it, whether or not the start worked.
	if _, werr := a.reconcileMetaPort(id, e); werr != nil && err == nil {
		err = werr
	}
	return err
}

// reconcileMetaPort makes the port in the meta file of a standby the port of its marker (instance.Manager.Managed), which
// is the authority: a re-pick of the port, a crash in the middle of it, or an older version may have left the two apart.
// It returns the entry with the port the instance has.
func (a *Agent) reconcileMetaPort(id int, e Entry) (Entry, error) {
	return syncMetaPort(func() (int, bool) {
		mk, err := a.mgr().Managed(id)
		return mk.Port, err == nil
	}, id, e, a.writeMeta)
}

// syncMetaPort is reconcileMetaPort with the marker's port (and whether there is a marker) given by portOf.
func syncMetaPort(portOf func() (int, bool), id int, e Entry, write func(int, Entry) error) (Entry, error) {
	port, ok := portOf()
	if !ok || port == 0 || port == e.Port {
		return e, nil
	}
	e.Port = port
	if err := write(id, e); err != nil {
		return e, fmt.Errorf("standby: recording the port %d of a standby: %w", port, err)
	}
	return e, nil
}

// memSource is what the share of a new instance reads of the instances of this server.
type memSource interface {
	IDs() []int
	CopyUnfinished(id int) bool
	Settings(id int) (instance.ManagedSettings, error)
}

// newInstanceShare is the share of an instance that is made on this server: 0 when the instance replaces one in place (it keeps its own) or when the
// phase has not touched the memory of the server (the instance is made as in 0.2.0), else the share of the calculator. The bounds come from the system
// database; when they cannot be read the provisional defaults are used, because the creation of an instance is never refused for memory.
func (a *Agent) newInstanceShare(ctx context.Context, id int, replaced *instance.ManagedSettings) int {
	return a.shareOfNew(ctx, id, replaced, a.mgr(), a.Svc.AccessSourceID())
}

func (a *Agent) shareOfNew(ctx context.Context, id int, replaced *instance.ManagedSettings, src memSource, baseID int) int {
	if replaced != nil {
		return 0
	}
	var all []instance.ManagedSettings
	var existing []instance.ExistingMem
	for _, other := range src.IDs() {
		if other == id || src.CopyUnfinished(other) {
			continue
		}
		s, err := src.Settings(other)
		if err != nil {
			continue
		}
		all = append(all, s)
		mem, err := instance.MemOfSettings(other, s)
		if err != nil {
			continue
		}
		existing = append(existing, instance.ExistingMem{ShareMB: s.MemoryShareMB, QuotaMB: s.MemoryMegabytes, Mem: mem})
	}
	if !instance.ServerTouched(all) {
		return 0
	}
	base, err := src.Settings(baseID)
	if err != nil {
		return 0
	}
	params := instance.DefaultCalcParams()
	if a.MemoryBounds != nil {
		if p, err := a.MemoryBounds(ctx); err == nil {
			params = p
		} else {
			a.Log.Warn("standby: the bounds of the memory calculator could not be read, the provisional defaults decide the share of the new instance", "error", err)
		}
	}
	phys := a.PhysicalMB
	if phys == nil {
		phys = physicalMB
	}
	mb, _ := phys()
	share, constrained := instance.NewInstanceShare(instance.ShareInput{PhysicalMB: mb, Existing: existing, Params: params, Profile: base.Profile,
		Custom: base.Custom, MaxConnections: base.MaxConnections})
	if constrained {
		a.Log.Warn("standby: the new instance has the smallest share and the server is above a bound of the memory calculator", "instance", id, "shareMB", share)
	}
	return share
}

func physicalMB() (int64, bool) {
	r := serverinfo.Resources(nil, nil)
	if r.Memory.TotalBytes == nil || *r.Memory.TotalBytes <= 0 {
		return 0, false
	}
	return *r.Memory.TotalBytes >> 20, true
}

// removeHalfMade removes the directory of standby id when a creation was cut off before the instance had a valid marker (the kill of kingresd right after the
// directory was made, or in the middle of the write of the marker, or in the middle of the removal of an unfinished copy): a directory that instance.Manager.Exists
// does not see, which InitStandby refuses with ErrExists on every try. The directory has to have no complete record of the standby of its own (the meta file), and
// instance.Manager.RemoveHalfMadeStandby proves the rest (no marker, no postmaster.pid, a standby or no role, and the mark of an unfinished copy or no data). An
// unproved directory stays, and the error says so (fail closed).
func (a *Agent) removeHalfMade(id int) error {
	dir, err := a.mgr().Dir(id)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(dir, metaFile)); err == nil || !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: the directory %s of the standby has a record file but no valid marker", ErrNotProvedStandby, dir)
	}
	removed, err := a.mgr().RemoveHalfMadeStandby(id, a.Svc.AccessSourceID())
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotProvedStandby, err)
	}
	if removed {
		a.Log.Warn("removed the leftover of a standby creation that was cut off", "instance", id)
	}
	return nil
}

// ErrNoFirstInstance means that the directory of the first instance of this server is gone. A server cannot make it
// again (versions up to 0.5.6 could delete it in a rebuild), so no standby is made or removed for it.
var ErrNoFirstInstance = errors.New("standby: this server has no instance: its first instance is gone and no call makes it again; remove the server from the cluster and add it again")

// firstInstance refuses when this server has lost its first instance.
func (a *Agent) firstInstance() error {
	if !a.Svc.Enabled() {
		return errors.New("standby: this server has no instance")
	}
	if !a.mgr().Exists(cluster.NodeID) {
		return ErrNoFirstInstance
	}
	return nil
}

// cutOffCopy says whether a copy into the existing directory id was cut off, so that its data must not be started.
func (a *Agent) cutOffCopy(id int) bool {
	if !a.mgr().CopyUnfinished(id) {
		return false
	}
	switch a.mgr().CopyStep(id) {
	case instance.CopyBackup, instance.CopyRewinding, instance.CopyRewound:
		return true
	}
	return !instance.IsStandbyDirID(id)
}

// standbyOfGroup proves that directory id is a standby of the group of e.
func (a *Agent) standbyOfGroup(ctx context.Context, id int, e Entry) error {
	r, exists, err := a.mgr().RoleOf(id)
	if err != nil || !exists || r.Group != e.Group {
		return fmt.Errorf("%w: instance %d is not a standby of shard group %d", ErrNotProvedStandby, id, e.Group)
	}
	return a.provedStandby(ctx, id, a.mgr().CopyUnfinished(id))
}

// firstInstanceStandbyOf says whether the first instance of this server is a standby of the group.
func (a *Agent) firstInstanceStandbyOf(group int32) bool {
	if !a.mgr().Exists(cluster.NodeID) {
		return false
	}
	r, exists, err := a.mgr().RoleOf(cluster.NodeID)
	return err == nil && exists && r.IsStandby() && r.Group == group
}
