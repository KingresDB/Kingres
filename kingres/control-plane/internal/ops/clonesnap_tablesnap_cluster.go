// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The classes of a table beyond the ordinary one (phase 23, design 14.1 and 14.3, build step 12): a reference table is copied like an ordinary one (the write of the statement
// reaches every node), a hash-distributed table is copied by the cut across the groups that kingres.copy_table_cut of kingres_shard 0.11 makes, into a table that is colocated with it.

// shardCutVersion is the version of kingres_shard that has kingres.copy_table_cut, kingres.node_extension_versions and kingres.lock_table_everywhere. Every group must run it
// (the cut and the lock reach every node), not only the group the leader's session is on.
const shardCutVersion = "0.11"

// diskMargin is added to the size of the table when the free space is checked: the copy has no index, so it is smaller than the table, and the margin is for what a copy
// needs besides its rows (the visibility map and the free space map of the new table, the WAL that is not archived yet).
const diskMarginPercent = 10

// tableClusterFindings are the checks of a snapshot of a table that need the cluster: the version of the extension on every group (a distributed table), and the free space of
// the servers that will hold the copy (choice 73 of the design). It returns the refusals and the warnings of the plan. A server that cannot be asked is a warning, because the
// plan of a table must work for a cluster whose servers are not all reachable; the task asks again at its first step.
func (o *Ops) tableClusterFindings(ctx context.Context, db string, f tsFacts, class string) (refusals []api.GoBackNote, warnings []string, err error) {
	if class == tsClassDistributed {
		n, err := o.shardVersionFinding(ctx, db, needCut)
		if err != nil {
			return nil, nil, err
		}
		if n != nil {
			return []api.GoBackNote{*n}, nil, nil
		}
	}
	refusals, warnings = o.tableDiskFindings(ctx, db, f, class)
	return refusals, warnings, nil
}

// shardNeed is what an operation needs of kingres_shard 0.11 on every group: the function that must exist (a regprocedure text) and what the operation is, for the message.
type shardNeed struct{ fn, what string }

var (
	// needCut is the cut of a snapshot of a distributed table (14.3).
	needCut = shardNeed{fn: "kingres.copy_table_cut(pg_catalog.regclass,pg_catalog.regclass,pg_catalog.int4)", what: "the snapshot of a distributed table"}
	// needLock is the lock of a table on every node (15.3, decision C-n), which the going back of a reference or a distributed table takes first.
	needLock = shardNeed{fn: "kingres.lock_table_everywhere(pg_catalog.regclass,pg_catalog.int4)", what: "going back to a snapshot of a reference or a distributed table"}
)

// shardVersionFinding is the refusal extension_version_required of 15.3 and 14.3: nil when every group runs kingres_shard 0.11 or later, and the function that the operation
// needs exists on the node that is asked.
func (o *Ops) shardVersionFinding(ctx context.Context, db string, need shardNeed) (*api.GoBackNote, error) {
	var note *api.GoBackNote
	err := o.asServiceRO(ctx, db, func(tx pgx.Tx) error {
		var has bool
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.to_regprocedure('kingres.node_extension_versions()') IS NOT NULL AND pg_catalog.to_regprocedure($1::pg_catalog.text) IS NOT NULL`, need.fn).Scan(&has); err != nil {
			return err
		}
		if !has {
			var v string
			if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT e.extversion::pg_catalog.text FROM pg_catalog.pg_extension e WHERE e.extname = 'kingres_shard'), '')`).Scan(&v); err != nil {
				return err
			}
			note = &api.GoBackNote{Code: string(problem.ExtensionVersionRequired),
				Detail: fmt.Sprintf("database %s runs kingres_shard %s: %s needs %s on every group (ALTER EXTENSION kingres_shard UPDATE).", db, versionOrNotInstalled(v), need.what, shardCutVersion)}
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT node_id, group_id, version FROM kingres.node_extension_versions() ORDER BY node_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var old []string
		for rows.Next() {
			var node, group int32
			var v *string
			if err := rows.Scan(&node, &group, &v); err != nil {
				return err
			}
			switch {
			case v == nil:
				old = append(old, fmt.Sprintf("group %d (node %d) could not be asked", group, node))
			case compareVersions(*v, shardCutVersion) < 0:
				old = append(old, fmt.Sprintf("group %d (node %d) runs kingres_shard %s", group, node, versionOrNotInstalled(*v)))
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(old) > 0 {
			note = &api.GoBackNote{Code: string(problem.ExtensionVersionRequired),
				Detail: fmt.Sprintf("database %s: %s; %s needs kingres_shard %s on every group (ALTER EXTENSION kingres_shard UPDATE).", db, strings.Join(old, ", "), need.what, shardCutVersion)}
		}
		return nil
	})
	return note, err
}

func versionOrNotInstalled(v string) string {
	if v == "" {
		return "(not installed)"
	}
	return v
}

// tableDiskFindings checks the free space of the instances that will hold the copy against the size of the table (choice 73): the heap of the table on the node that is asked,
// with a margin. An ordinary table is on the map group only (with its standbys); a reference table is on every instance; a distributed table is on every group, and the size is the
// one of the buckets that the node of the leader holds, so it is an estimate for the other groups (the plan says so). An instance with no measured free space is skipped.
func (o *Ops) tableDiskFindings(ctx context.Context, db string, f tsFacts, class string) (refusals []api.GoBackNote, warnings []string) {
	refusals, warnings, measured := o.tableDiskCheck(ctx, db, f, class)
	if !measured {
		return nil, nil
	}
	switch class {
	case tsClassReference:
		warnings = append(warnings, "a reference table is copied into a reference table: every server holds the copy.")
	case tsClassDistributed:
		warnings = append(warnings, "a distributed table is copied by a cut across its groups: for the milliseconds of the cut transactions that are about to commit on more than one group wait, and each group keeps a long transaction for the copy (it holds back the vacuum of the database for that time). The copy is a table of the colocation group of the source and moves with it. The space is estimated from the buckets that the first server holds.")
	}
	return refusals, warnings
}

// tableDiskCheck is the free-space check alone, with the warnings of the servers that could not be asked; measured is false when no instance answered (no report is no check).
func (o *Ops) tableDiskCheck(ctx context.Context, db string, f tsFacts, class string) (refusals []api.GoBackNote, warnings []string, measured bool) {
	reports, unreachable, mixed := o.collectStorageReports(ctx, db)
	if len(reports) == 0 {
		return nil, nil, false
	}
	need := f.Heap + f.Heap*diskMarginPercent/100
	sort.Slice(reports, func(i, j int) bool {
		if reports[i].ServerID != reports[j].ServerID {
			return reports[i].ServerID < reports[j].ServerID
		}
		return reports[i].InstanceID < reports[j].InstanceID
	})
	for _, r := range reports {
		if class == tsClassOrdinary && r.GroupID != 0 {
			continue
		}
		if r.DataDirFreeBytes <= 0 || need <= 0 || r.DataDirFreeBytes >= need {
			continue
		}
		refusals = append(refusals, api.GoBackNote{Code: string(problem.InsufficientDisk),
			Detail: fmt.Sprintf("server %s, instance %d (group %d): %d bytes are free and the copy of the table needs about %d.", r.ServerID, r.InstanceID, r.GroupID, r.DataDirFreeBytes, need)})
	}
	for _, s := range unreachable {
		warnings = append(warnings, fmt.Sprintf("the free space of server %s could not be checked: it did not answer.", s))
	}
	for _, s := range mixed {
		warnings = append(warnings, fmt.Sprintf("the free space of server %s could not be checked: it runs an earlier version.", s))
	}
	return refusals, warnings, true
}

// tsPlaceSnapshotTable turns the empty snapshot table into the class of the source: a reference table for a reference source, a distributed table colocated with the source for a
// distributed one (14.1). It is repeatable: a table that is already registered is left as it is.
func (o *Ops) tsPlaceSnapshotTable(ctx context.Context, in tableSnapInput, f tsFacts, snap, src string) error {
	if in.TableClass != tsClassReference && in.TableClass != tsClassDistributed {
		return nil
	}
	return o.asService(ctx, in.Database, func(tx pgx.Tx) error {
		var there bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres.dist_table dt WHERE dt.relid::pg_catalog.oid = $1::pg_catalog.text::pg_catalog.regclass::pg_catalog.oid)`, snap).Scan(&there); err != nil {
			return err
		}
		if there {
			return nil
		}
		if in.TableClass == tsClassReference {
			_, err := tx.Exec(ctx, `SELECT kingres.create_reference_table($1::pg_catalog.text::pg_catalog.regclass)`, snap)
			return err
		}
		if f.DistColumn == "" {
			return closureErr(problem.TableNotSupported, false, "the table %s.%s has no distribution column in the catalog", in.Schema, in.Table)
		}
		_, err := tx.Exec(ctx, `SELECT kingres.create_distributed_table($1::pg_catalog.text::pg_catalog.regclass, $2::pg_catalog.text::pg_catalog.name, $3::pg_catalog.text::pg_catalog.regclass)`, snap, f.DistColumn, src)
		return err
	})
}

// tsCopyDistributed runs the cut of 14.3 through kingres.copy_table_cut and returns the rows that it copied on every group. The extension raises the barrier, waits for the
// transactions in their second phase, looks for prepared transactions inside the barrier, takes a REPEATABLE READ snapshot on every group, lowers the barrier and checks that it
// stayed up, then every group copies its own rows; an attempt that fails one of these checks is repeated, up to three times. A repeated step starts from an empty table: the
// commits of the groups are not one act, so a copy that was cut short is never completed.
func (o *Ops) tsCopyDistributed(ctx context.Context, c *pgx.Conn, in tableSnapInput, s clonesnap.Settings) (int64, error) {
	var recorded *int64
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT rows_total FROM kingres_cp.table_snapshot WHERE id = $1`, in.Snapshot).Scan(&recorded)
	}); err != nil {
		return 0, err
	}
	snap := snapshotTableName(in.physical())
	if recorded != nil {
		return *recorded, nil // the copy finished before this step was repeated
	}
	if _, err := c.Exec(ctx, `SELECT pg_catalog.set_config('statement_timeout', $1::pg_catalog.text, false)`, fmt.Sprint(s.TableSnapshots.MaxCopySeconds*1000)); err != nil {
		return 0, err
	}
	if _, err := c.Exec(ctx, `TRUNCATE TABLE `+snap); err != nil {
		return 0, closureErr(problem.Unprocessable, true, "the snapshot table could not be emptied before the copy: %v", firstSentence(err))
	}
	watch, err := o.Service.ServiceConn(ctx, in.Database)
	if err != nil {
		return 0, closureErr(problem.ServerUnreachable, true, "the service role cannot connect to the database now")
	}
	defer func() { _ = watch.Close(context.WithoutCancel(ctx)) }()
	var rows int64
	if err := o.tsCopyChecked(ctx, c, in, func(tx pgx.Tx) error {
		stop := watchStalledCut(ctx, watch, sourceTableName(in.Schema, in.Table), c.PgConn().PID())
		// copy_table_cut(source, target, attempts): the snapshot table is the empty target
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(rows_copied), 0)::pg_catalog.int8 FROM kingres.copy_table_cut($1::pg_catalog.text::pg_catalog.regclass, $2::pg_catalog.text::pg_catalog.regclass, 3)`,
			sourceTableName(in.Schema, in.Table), snap).Scan(&rows); err != nil {
			if stop() {
				return closureErr(problem.SourceBusy, true, "a statement that needs %s.%s for itself waited behind the copy, and reading and writing sessions behind that statement; the copy was stopped so that they run, and is taken again", in.Schema, in.Table)
			}
			return cutError(err)
		}
		stop()
		return nil
	}); err != nil {
		return 0, err
	}
	return rows, nil
}

// cutError turns the error of kingres.copy_table_cut into the error of the task: a prepared transaction that stays is in_doubt_transactions, a barrier that another caller
// replaced on every attempt is source_busy (the design's barrier_contended), and the rest is a copy that could not be made (retryable).
func cutError(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch {
		case strings.HasPrefix(pe.Message, "in_doubt_transactions"):
			return closureErr(problem.InDoubtTransactions, false, "%s", pe.Message)
		case strings.HasPrefix(pe.Message, "barrier_contended"):
			return closureErr(problem.SourceBusy, true, "%s", pe.Message)
		}
	}
	return closureErr(problem.Unprocessable, true, "the rows could not be copied: %v", firstSentence(err))
}
