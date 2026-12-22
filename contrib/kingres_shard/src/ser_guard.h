/*-------------------------------------------------------------------------
 *
 * ser_guard.h
 *	  kingres_shard.serializable_across_groups: a SERIALIZABLE transaction that
 *	  works on more than one shard group (ADR 0064, issue 54).
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/ser_guard.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_SER_GUARD_H
#define KINGRES_SHARD_SER_GUARD_H

#include "node_conn.h"

#define KS_SER_ALLOW 0
#define KS_SER_WARN 1
#define KS_SER_REFUSE 2
#define KS_SER_ENFORCE 3

extern PGDLLIMPORT int kingres_shard_serializable_across_groups;

extern void kingres_shard_ser_guard_init(void);

/*
 * The transaction is about to send work of a user statement (a read, a write, a lock of a
 * routed write) to the node of kc.  Does nothing unless the transaction is SERIALIZABLE.
 */
extern void kingres_shard_ser_note_conn(KsConn *kc);

/*
 * The mode this transaction runs under, latched at the first note (SET LOCAL or a reload later in the transaction changes nothing for it), or -1 when the guard
 * does not look at it (not SERIALIZABLE, or inside a control call).
 */
extern int	kingres_shard_ser_xact_mode(void);

/* The shard group of a registered node, or -1000 when it is not (or no longer) in the catalog. */
extern int	kingres_shard_ser_group_of_node(int node_id);
#define KS_SER_NO_GROUP (-1000)

#endif							/* KINGRES_SHARD_SER_GUARD_H */
