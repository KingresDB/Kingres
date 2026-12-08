/*-------------------------------------------------------------------------
 *
 * atomic_read.h
 *	  Atomic visibility of distributed transactions (phase 8, increments P8-2 and P8-3): the reader of a covered statement.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/atomic_read.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_ATOMIC_READ_H
#define KINGRES_SHARD_ATOMIC_READ_H

#include "postgres.h"

#include "commands/explain.h"
#include "commands/explain_state.h"
#include "nodes/params.h"

#include "node_conn.h"

/* the hooks of the reader: ExecutorStart (the rounds, the validation, the snapshot swap), ExecutorRun and ProcessUtility (the nesting level), ExecutorEnd (the helpers) */
extern void kingres_shard_av_read_init(void);

/* the line "Atomic visibility: ..." of EXPLAIN, printed once by the first scan of the statement that reaches it */
extern void kingres_shard_av_explain(ExplainState *es);

/*
 * The planner asks (design 3.4, N3): may this statement be covered, so that a repartitioned join must not be planned (the complete scan answers,
 * ADR 0022)?  True in the mode enforce with kingres_shard.atomic_visibility_avoid_repartition for a top-level statement of a transaction that has not
 * written.
 */
extern bool kingres_shard_av_planning_avoids_repartition(void);

#endif							/* KINGRES_SHARD_ATOMIC_READ_H */
