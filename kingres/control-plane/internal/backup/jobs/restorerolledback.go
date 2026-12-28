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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The end of a restore that the administrator rolled back on the servers with the local rollback (restoreinst.LocalRollback). The local rollback needs no system database, so
// it cannot end the restore there: the task of the restore stayed running and the restore stayed open in the old system database that came back, the executor went on
// "continuing" the restore from its journal for ever, and backups and restore points were refused. The journal of a server that was rolled back says so; from it the restore
// is ended as rolled back once every server is rolled back, and it is never continued before that.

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
// this call ended it. An error means that the end is not finished (servers that are not rolled back yet, or a system database that does not answer) and is asked for again.
func (t *Tasks) endRolledBack(ctx context.Context, j restorestate.Journal) (handled, ended bool, err error) {
	if (j.Kind != "cluster" && j.Kind != "instance") || t.Restore == nil || t.Peers == nil || t.Sys == nil {
		return false, false, nil
	}
	// a restore that has ended has no marker here: ask only about one that may be open (rolled back here, or a part of a cluster restore that would be continued)
	continuing := j.Kind == "cluster" && j.TaskID != 0 && j.Executor == t.Self && j.Done(stepStopped) && !j.Done(stepReconciled)
	if !j.RolledBack() && !continuing {
		return false, false, nil
	}
	servers, waiting, seen := t.rolledBackServers(ctx, j)
	if !seen {
		return false, false, nil
	}
	if len(waiting) > 0 {
		return true, false, fmt.Errorf("restore %d was rolled back with rollback-local and is not continued; it ends when every server is rolled back: run `kingres-cli backup restore rollback-local --restore %d` on %s", j.RestoreID, j.RestoreID, strings.Join(waiting, ", "))
	}
	var open bool
	var taskID int64
	if err := t.Sys(ctx, func(c *pgx.Conn) error {
		r, err := catalog.GetRestore(ctx, c, j.RestoreID)
		if errors.Is(err, catalog.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if r.TaskID != nil {
			taskID = *r.TaskID
		}
		open = r.State == "planned" || r.State == "running"
		if taskID == 0 {
			return nil
		}
		var live bool
		if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.task WHERE id = $1 AND state IN ('pending', 'running', 'paused'))`, taskID).Scan(&live); err != nil {
			return err
		}
		open = open || live
		return nil
	}); err != nil {
		return true, false, fmt.Errorf("restore %d is rolled back on every server; reading it in the system database: %w", j.RestoreID, err)
	}
	if !open {
		return true, false, nil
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
