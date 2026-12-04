// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"strconv"
)

// The part of the give-way function (rule 6, design section 12) that only the server can read, at the start of a slice and in the chunk session of the
// instance: what is unfinished in the catalog of kingres_shard (a bucket move or an online table operation, started by a task or by SQL), and, on a
// standby, how far behind its replay is. A read that fails is a reason to give way (fail closed). The statements name every object with its schema.

// Reasons the server gives (the "stop" of the slice answer).
const (
	StopBucketMove    = "bucketMove"
	StopTableOp       = "tableOperation"
	StopReplayBehind  = "replayBehind"
	StopStateUnknown  = "stateUnknown"
	catalogProbeSQL   = `SELECT pg_catalog.to_regclass('kingres.bucket_move') IS NOT NULL AND pg_catalog.to_regclass('kingres.table_operation') IS NOT NULL`
	bucketMoveOpenSQL = `SELECT EXISTS (SELECT 1 FROM kingres.bucket_move WHERE finished_at IS NULL AND phase NOT IN ('done', 'failed', 'cancelled'))`
	tableOpOpenSQL    = `SELECT EXISTS (SELECT 1 FROM kingres.table_operation WHERE finished_at IS NULL AND phase NOT IN ('done', 'failed', 'cancelled'))`
	// The replay delay of a standby is the age of its last replayed commit while WAL that it has received is not replayed yet (an idle primary has no
	// recent commit, and a standby that is caught up is not late).
	replayDelaySQL = `SELECT pg_catalog.pg_is_in_recovery(),
       CASE WHEN pg_catalog.pg_last_wal_receive_lsn() IS NOT DISTINCT FROM pg_catalog.pg_last_wal_replay_lsn() THEN 0::pg_catalog.int8
            ELSE COALESCE((EXTRACT(EPOCH FROM (pg_catalog.clock_timestamp() - pg_catalog.pg_last_xact_replay_timestamp())) * 1000)::pg_catalog.int8, 0::pg_catalog.int8) END`
)

// ServerReasons reads the reasons to give way that a server can see, in the database the connection is in. maxReplayMillis is limits.maxReplayDelayMillis
// (0: the replay is not read). It returns "" when nothing holds. The catalog of kingres_shard is read only where its tables exist.
func ServerReasons(ctx context.Context, q Querier, maxReplayMillis int) string {
	if maxReplayMillis > 0 {
		var inRecovery bool
		var delay int64
		if err := q.QueryRow(ctx, replayDelaySQL).Scan(&inRecovery, &delay); err != nil {
			return StopStateUnknown
		}
		if inRecovery && delay > int64(maxReplayMillis) {
			return StopReplayBehind + ":" + strconv.FormatInt(delay, 10)
		}
	}
	var has bool
	if err := q.QueryRow(ctx, catalogProbeSQL).Scan(&has); err != nil {
		return StopStateUnknown
	}
	if !has {
		return ""
	}
	var open bool
	if err := q.QueryRow(ctx, bucketMoveOpenSQL).Scan(&open); err != nil {
		return StopStateUnknown
	}
	if open {
		return StopBucketMove
	}
	if err := q.QueryRow(ctx, tableOpOpenSQL).Scan(&open); err != nil {
		return StopStateUnknown
	}
	if open {
		return StopTableOp
	}
	return ""
}
