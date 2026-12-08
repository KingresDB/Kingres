// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
)

// The upgrade of the cluster (phase 19) as a cluster restore meets it (backup design 24): a failed upgrade has no rollback in 0.3.0, its stop state is answered by a restore of
// the cluster from a backup taken before it began (a backup is refused while the state is mixed, so every backup is from before). The plan names the unfinished upgrade, the
// typed confirmation names it by its id, and the restore ends it.

// UpgradeInfoOf makes the description of the unfinished upgrade from what the system database says: the state of the cluster (none or mixed) and its target, the id of the
// newest task cluster.upgrade (0 when there is none) and whether that task is unfinished (pending, running or paused). It is nil when no upgrade is unfinished: the state is none
// and no run is. The id of the upgrade is the id of the task, or the target version when the state is mixed and no task is known.
func UpgradeInfoOf(state, target string, taskID int64, taskUnfinished bool) *restoreplan.UpgradeInfo {
	if state != "mixed" && !taskUnfinished {
		return nil
	}
	name := target
	if taskID > 0 {
		name = strconv.FormatInt(taskID, 10)
	}
	if name == "" {
		name = "unknown"
	}
	return &restoreplan.UpgradeInfo{Name: name, Target: target, State: state}
}

// ReadUpgrade reads the unfinished upgrade of the cluster from the system database.
func ReadUpgrade(ctx context.Context, db catalog.DB) (*restoreplan.UpgradeInfo, error) {
	var state string
	var target *string
	if err := db.QueryRow(ctx, `SELECT state, target FROM kingres_cp.cluster_upgrade_state`).Scan(&state, &target); err != nil {
		return nil, err
	}
	var id int64
	var st string
	err := db.QueryRow(ctx, `SELECT id, state FROM kingres_cp.task WHERE kind IN ('cluster.upgrade', 'cluster.upgrade.image') ORDER BY id DESC LIMIT 1`).Scan(&id, &st)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	tgt := ""
	if target != nil {
		tgt = *target
	}
	return UpgradeInfoOf(state, tgt, id, st == "pending" || st == "running" || st == "paused"), nil
}
