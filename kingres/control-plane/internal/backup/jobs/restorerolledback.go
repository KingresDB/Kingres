// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The end of a restore that the administrator rolled back on the servers with the local rollback (restoreinst.LocalRollback). The local rollback needs no system database, so
// it cannot end the restore there: the task of the restore stayed running and the restore stayed open in the old system database that came back, the executor went on
// "continuing" the restore from its journal for ever, and backups and restore points were refused. The journal of a server that was rolled back says so; from it the restore
// is ended as rolled back once every server is rolled back, and it is never continued before that.

// RestoreEndFenceTask is the number under which the manager leader fences the calls that it makes about a restore outside a run of its task: ending a restore that was
// rolled back and reading the journals before a takeover (the same convention as credsvc.ReconcileFenceTask, 1<<40, and the ones that follow it). The epoch is the term of
// the leader, so that a leader that was overtaken is refused.
const RestoreEndFenceTask int64 = 1 << 43

// EndFence is that token for the restore of the journal j. Every restore has a number of its own, taken from the time it began: the term of the leader is kept in the
// system database, a restore of a cluster sets it back, and the servers remember the highest epoch they saw under a number. With one number for all restores, a later
// restore would be refused as fenced.
func EndFence(j restorestate.Journal, term int64) fence.Token {
	task := RestoreEndFenceTask
	if len(j.Steps) > 0 && j.Steps[0].At.Unix() > 0 {
		task += j.Steps[0].At.Unix()
	}
	return fence.Token{Task: task, Epoch: term}
}

// ErrEndsOnTheLeader says that the restore that was rolled back is still open and that this server is not the one that ends it: the manager leader does. It is asked for
// again (the leadership may move here) and is not worth a line in the log.
var ErrEndsOnTheLeader = errors.New("the restore that was rolled back is ended by the manager leader")

// rolledBackServers asks every server about the restore of the journal j: waiting are the servers that the restore still holds (or that do not answer), and seen says that
// the journal of one of them records a local rollback.
func (t *Tasks) rolledBackServers(ctx context.Context, j restorestate.Journal) (servers, waiting []string, seen bool) {
	seen = j.RolledBack()
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		// the list of the servers is in the system database, which may be stopped: the journal knows the servers of the primaries
		servers = nil
		for _, s := range j.Primaries {
			if !slices.Contains(servers, s) {
				servers = append(servers, s)
			}
		}
		if !slices.Contains(servers, t.Self) {
			servers = append(servers, t.Self)
		}
		slices.Sort(servers)
	}
	for _, s := range servers {
		rep, err := t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FenceGet, RestoreID: j.RestoreID})
		switch {
		case err != nil:
			waiting = append(waiting, s+" (does not answer)")
		case rep.Held:
			waiting = append(waiting, s)
		}
		if err == nil && rep.Journal != nil && rep.Journal.RolledBack() {
			seen = true
		}
	}
	return servers, waiting, seen
}

// endRolledBack ends the restore of the journal j when a local rollback was made for it: handled says that one was (the restore must not be continued then) and ended that
// this call ended it. An error means that the end is not finished (servers that are not rolled back yet, a system database that does not answer, or another server is the
// leader) and is asked for again.
//
// The system database is read first: a restore that is no longer open there is finished, on every server. Only the manager leader then asks the servers and ends the
// restore: the calls that hold and release a server are taken from the leader, with its fence (a server that was rolled back holds no marker any more and so knows no
// executor of the restore).
func (t *Tasks) endRolledBack(ctx context.Context, j restorestate.Journal) (handled, ended bool, err error) {
	if (j.Kind != "cluster" && j.Kind != "instance") || t.Restore == nil || t.Peers == nil || t.Sys == nil {
		return false, false, nil
	}
	if !j.RolledBack() {
		// not rolled back here: only the part of a cluster restore that would be continued has to know whether the other servers were (they accept the executor of a
		// restore while they are held by it, and a server that was rolled back refuses it)
		if j.Kind != "cluster" || j.TaskID == 0 || j.Executor != t.Self || !j.Done(stepStopped) || j.Done(stepReconciled) {
			return false, false, nil
		}
		_, waiting, seen := t.rolledBackServers(ctx, j)
		if !seen {
			return false, false, nil
		}
		return true, false, rollbackWanted(j.RestoreID, waiting)
	}
	open, taskID, found, err := t.openRestore(ctx, j.RestoreID)
	if err != nil {
		return true, false, fmt.Errorf("restore %d was rolled back with rollback-local on this server and is not continued; it ends when rollback-local has been run on every server and the system database answers: %w", j.RestoreID, err)
	}
	if !found {
		// the database that answers does not know the restore: it may be the restored one of a server that is not rolled back yet
		if t.LeaderTerm != nil {
			if _, leads := t.LeaderTerm(); leads {
				// Said in the log: a leader that stays silent would leave a restore that never ends without a word.
				return true, false, fmt.Errorf("restore %d was rolled back with rollback-local on this server, but the system database that answers has no record of its task, so this leader does not end it: run rollback-local on every server that has not had it", j.RestoreID)
			}
		}
		return true, false, ErrEndsOnTheLeader
	}
	if !open {
		return true, false, nil
	}
	if t.LeaderTerm != nil {
		term, leads := t.LeaderTerm()
		if !leads {
			return true, false, ErrEndsOnTheLeader
		}
		ctx = fence.With(ctx, EndFence(j, term))
	}
	servers, waiting, _ := t.rolledBackServers(ctx, j)
	if len(waiting) > 0 {
		return true, false, rollbackWanted(j.RestoreID, waiting)
	}
	if h, ok := t.Hooks.(ClusterHooks); ok && j.Kind == "cluster" {
		if err := h.Release(ctx); err != nil {
			return true, false, fmt.Errorf("letting the clients in: %w", err)
		}
	}
	doc, _ := json.Marshal(map[string]any{"code": task.CodeCanceled, "message": "the restore was rolled back on the servers with rollback-local", "retryable": false})
	if err := t.Sys(ctx, func(c *pgx.Conn) error {
		// the row is ended directly: its lease is held by the run that stopped with the system database, for hours, so that no cancel reaches it
		if _, err := c.Exec(ctx, `UPDATE kingres_cp.task SET state = 'failed', error = $2::jsonb, cancel_requested = false, lease_holder = NULL, lease_expires_at = NULL, updated_at = now()
			WHERE id = $1 AND kind IN ($3, $4) AND state IN ('pending', 'running', 'paused')`, taskID, string(doc), KindRestoreCluster, KindRestoreInstance); err != nil {
			return fmt.Errorf("ending the task of the restore: %w", err)
		}
		r, err := catalog.GetRestore(ctx, c, j.RestoreID)
		if errors.Is(err, catalog.ErrNotFound) || (err == nil && r.State != "planned" && r.State != "running") {
			return nil
		}
		if err != nil {
			return err
		}
		return catalog.FinishRestore(ctx, c, j.RestoreID, "rolledBack", map[string]any{"rolledBackAt": t.now().UTC(), "by": "rollback-local", "cluster": j.Kind == "cluster"})
	}); err != nil {
		return true, false, err
	}
	for _, s := range servers {
		// nothing is held any more; this removes what is left of the restore, its state files among it (a server that does not take it does so at its next start)
		_, _ = t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FenceDelete, RestoreID: j.RestoreID, KeepJournal: true})
	}
	return true, true, nil
}

func rollbackWanted(restoreID int64, waiting []string) error {
	return fmt.Errorf("restore %d was rolled back with rollback-local and is not continued; it ends when every server is rolled back: run `kingres-cli backup restore rollback-local --restore %d` on %s", restoreID, restoreID, strings.Join(waiting, ", "))
}

// openRestore reads in the system database whether the restore or its task is still open.
func (t *Tasks) openRestore(ctx context.Context, restoreID int64) (open bool, taskID int64, found bool, err error) {
	err = t.Sys(ctx, func(c *pgx.Conn) error {
		r, err := catalog.GetRestore(ctx, c, restoreID)
		if errors.Is(err, catalog.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		open = r.State == "planned" || r.State == "running"
		if r.TaskID == nil {
			return nil
		}
		taskID = *r.TaskID
		var live bool
		if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.task WHERE id = $1 AND state IN ('pending', 'running', 'paused'))`, taskID).Scan(&live); err != nil {
			return err
		}
		open = open || live
		return nil
	})
	return open, taskID, found, err
}
