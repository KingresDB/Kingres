/*-------------------------------------------------------------------------
 *
 * xgate.h
 *	  The group gates of kingres_shard.serializable_across_groups = enforce
 *	  (issue 99, ADR 0085, design/serializable-across-groups-issue99.md).
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/xgate.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_XGATE_H
#define KINGRES_SHARD_XGATE_H

#include "lib/stringinfo.h"
#include "node_conn.h"

/* kingres_shard.xg_gate_timeout and kingres_shard.xg_idle_timeout, in milliseconds; kingres_shard.cross_group (the hint) */
extern PGDLLIMPORT int kingres_shard_xg_gate_timeout;
extern PGDLLIMPORT int kingres_shard_xg_idle_timeout;
extern PGDLLIMPORT bool kingres_shard_xg_cross_group;

extern void kingres_shard_xg_init(void);

/*
 * A new remote branch of this transaction is about to begin on kc (begin_xact, remote transaction not open yet).  In enforce mode
 * this registers the group, late-gates the branches that already exist when this is the second group (before anything is sent to
 * the new one), refuses what the mode refuses, and returns true when the new branch must take its gate in its own BEGIN batch (a
 * fresh gate).  False: begin as before.
 */
extern bool kingres_shard_xg_branch_begin(KsConn *kc);

/* The statements of a fresh gate, appended to the BEGIN batch (after the fixed settings and the term claim, before the first query). */
extern void kingres_shard_xg_append_fresh_gate(StringInfo buf);

/* The statements of a late gate on a branch whose snapshot is already taken. */
extern const char *kingres_shard_xg_late_gate_sql(void);

/*
 * A statement of a gate failed on kc (inside PG_CATCH of the caller): turns what the node said into the error of the mode
 * (40001 busy, timeout or failed check; 42501 without the role) and marks the transaction as doomed.  Returns when the error
 * is not one of the gate's (the caller re-throws it).
 */
extern void kingres_shard_xg_gate_failed(KsConn *kc, bool fresh);
extern bool kingres_shard_xg_branch_lost(KsConn *kc);

/* The gate of kc was taken (a counter, the branch is gated). */
extern void kingres_shard_xg_branch_gated(KsConn *kc, bool fresh);

/* ser_guard.c: the work of this transaction opened a table of the user on the local group. */
extern void kingres_shard_xg_reach_local(void);

/* The start of every statement: counts it, and refuses it when the transaction is doomed. */
extern void kingres_shard_xg_statement_start(void);

/* True when this transaction is latched as enforce (and so gates). */
extern bool kingres_shard_xg_active(void);

/* Called at the top of the pre-commit of node_conn.c: a doomed transaction does not commit. */
extern void kingres_shard_xg_precommit_check(void);

/* Installs the ProcessUtility hook (the hint, the notes of local utility statements, the doom); called last in _PG_init. */
extern void kingres_shard_xg_install_hooks(void);

#endif							/* KINGRES_SHARD_XGATE_H */
