/*-------------------------------------------------------------------------
 *
 * fanout.h
 *	  The "Kingres Fan-out Write" custom scan: one statement executed on several
 *	  nodes in the same distributed transaction.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/fanout.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_FANOUT_H
#define KINGRES_SHARD_FANOUT_H

#include "postgres.h"

#include "nodes/parsenodes.h"
#include "nodes/pg_list.h"
#include "nodes/plannodes.h"

/* One node a statement is executed on; the local node is run through SPI. */
typedef struct KsFanTarget
{
	char	   *host;
	int			port;
	bool		is_local;
	int			group_id;		/* the shard group of the node (a write to a distributed table; -1 when not set) */
} KsFanTarget;

extern void kingres_shard_fanout_init(void);

/*
 * The plan that runs sql on every target, in the order of the list (the same
 * order on every node, so that concurrent statements lock in the same order).
 * all_rows: the result rows and counts of every node are added (a write to a
 * distributed table, whose nodes hold different rows); otherwise the copies of
 * a reference table must agree and the local result is returned.
 */
extern PlannedStmt *kingres_shard_make_fanout_plan(Query *parse, char *sql,
													List *targets, bool all_rows,
													List *relids, List *locknames);

/*
 * The plan of a colocated INSERT ... SELECT that every group runs whole (design 11.7).  sql starts
 * with the marker of pushdown.h; place is the placement number of the colocation group the
 * statement was decided with; relids are the relations of the statement (the plan remembers what
 * each was and checks it when it starts).
 */
/* A MERGE that every group runs (colocated: mergeinfo NIL) or whose source this node reads and routes (mergeinfo: source SELECT, shipped columns, first array parameter, no group is skipped). */
extern PlannedStmt *kingres_shard_make_merge_plan(Query *parse, char *sql, List *targets, int64 place, List *relids,
												   List *mergeinfo);

/* An UPDATE ... FROM or DELETE ... USING of a distributed table (write_from.c): colocated when mergeinfo is NIL, else the read side is read here and sent to the groups (mergeinfo: source SELECT, shipped columns, first array parameter, 0, 1 when every group gets every row). */
extern PlannedStmt *kingres_shard_make_write_join_plan(Query *parse, char *sql, List *targets, int64 place, List *relids,
													   List *mergeinfo);

/* A write to a reference table whose source this node reads once and sends to every node (M5): mergeinfo as for kingres_shard_make_merge_plan. */
extern PlannedStmt *kingres_shard_make_fanout_plan_shipped(Query *parse, char *sql, List *targets, List *relids,
															List *locknames, List *mergeinfo);

extern PlannedStmt *kingres_shard_make_insert_select_plan(Query *parse, char *sql, List *targets,
														   int64 place, List *relids);

/*
 * The statement that serializes writers of one reference table on a node (see
 * fanout.c); also used by add_node().
 */
extern char *kingres_shard_refwrite_lock_sql(const char *qualified_name);

/* Lock every reference table on every node, as their writers do (add_node, S2-07). */
extern void kingres_shard_lock_all_reference_tables(void);

/*
 * Consume the one-shot mark of a local part: true when the statement being planned is
 * the one that this backend has just handed to SPI as a local part, which the planner must
 * then plan for this node only.  Called once at the entry of the planner hook.
 */
extern bool kingres_shard_local_part_take(const char *query_string);

/*
 * Run a statement through SPI (already connected) as a local part: it is marked
 * by the one-shot flag and planned for this node only.  Used by the batch sender for the origin's own group.
 */
extern struct PortalData *kingres_shard_spi_local_part_cursor(const char *sql, int nargs, Oid *argtypes,
															  Datum *values, const char *nulls);
extern int	kingres_shard_spi_local_part(const char *sql, int nargs, Oid *argtypes,
										  Datum *values, const char *nulls);

/*
 * Refuse a write that other nodes take part in when the session's
 * session_replication_role is not "origin" (S6-04): the setting turns off
 * triggers, foreign key actions among them, and it is not sent to the other
 * nodes, so the origin would skip what the others do.
 */
extern void kingres_shard_refuse_replica_role(const char *what);

/* A statement that a trigger of a foreign key plans: it runs on this node's rows only (S6-01). */
extern bool kingres_shard_in_ri_action(Query *parse);

/* Take the writer lock of a reference table on this node (until the end of the transaction). */
extern void kingres_shard_lock_reference_table(const char *qualified_name);

#endif							/* KINGRES_SHARD_FANOUT_H */
