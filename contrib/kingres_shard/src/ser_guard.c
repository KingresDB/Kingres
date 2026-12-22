/*-------------------------------------------------------------------------
 *
 * ser_guard.c
 *	  kingres_shard.serializable_across_groups (ADR 0064, issue 54).
 *
 * PostgreSQL finds a serialization anomaly from the reads and writes that one node sees.  The
 * nodes of a cluster do not share them, so two SERIALIZABLE transactions that each read rows on
 * two shard groups and write different ones can both commit (write skew across groups).  This
 * cannot be fixed without a global conflict detector; what the extension does is to say so.
 *
 * The setting has three values: allow (nothing), warn (the default: one WARNING for the
 * transaction, at the moment its work reaches a second shard group) and refuse (the statement
 * that would reach the second group fails with 0A000, before it sends anything to that group).
 * REPEATABLE READ and READ COMMITTED are not looked at: their anomalies are not the ones of
 * SERIALIZABLE and no setting is promised for them.
 *
 * A group is reached by a statement of a user in two ways: through a session to a node (a
 * routed statement, a scan, a fan-out write to a distributed table, COPY and batched inserts;
 * every one of them calls kingres_shard_ser_note_conn before it sends anything), and by the
 * local node when the executor of a statement opened a table of the user (any table that is
 * not a reference table, distributed or not) on a node that holds a shard group.  The hook is
 * the one of ExecutorStart, after the plan is initialised and before it runs, so that a
 * refused statement returns no row and a cursor counts when it is opened.  A local COPY into
 * or out of a table does not go through the executor and is not noted.  Not counted: the
 * lock that a write to a reference table takes on every node, what runs inside a control call (control
 * calls are refused in a SERIALIZABLE transaction anyway), the propagation of DDL, the moves
 * of buckets and the other work of the extension on its own tables, and the writes to
 * reference tables, which go to every node (every node then sees the same transactions, which
 * is what its own detection needs).
 *
 * The first group is remembered for the transaction (a sub-transaction that is rolled back
 * does not forget it: the reads it made are still held by PostgreSQL, too).  With refuse
 * nothing else is remembered, so a statement that failed and was caught (an exception block, a
 * savepoint) cannot be followed by one that succeeds on another group.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/ser_guard.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/xact.h"
#include "catalog/pg_class.h"
#include "executor/executor.h"
#include "miscadmin.h"
#include "utils/guc.h"
#include "utils/lsyscache.h"

#include "catalog.h"
#include "kingres_shard.h"
#include "ser_guard.h"
#include "xgate.h"

int			kingres_shard_serializable_across_groups = KS_SER_WARN;

static const struct config_enum_entry ser_options[] = {
	{"allow", KS_SER_ALLOW, false},
	{"warn", KS_SER_WARN, false},
	{"refuse", KS_SER_REFUSE, false},
	{"enforce", KS_SER_ENFORCE, false},
	{NULL, 0, false}
};

#define KS_NO_GROUP KS_SER_NO_GROUP

/* The state of the transaction: the first group its work reached, and whether the warning was given. */
static int	first_group = KS_NO_GROUP;
static bool warned = false;

/* The mode of this transaction, latched at the first look (enforce, issue 99: a mode that changes in the middle of a transaction must not leave a later group ungated). -1: not latched. */
static int	latched_mode = -1;

static ExecutorStart_hook_type prev_ExecutorStart = NULL;

/* The group of a node, or KS_NO_GROUP when the node is not (or no longer) in the catalog. */
int
kingres_shard_ser_group_of_node(int node_id)
{
	const KsCatalog *cat = kingres_shard_catalog();
	ListCell   *lc;

	if (!cat->present)
		return KS_NO_GROUP;
	foreach(lc, cat->nodes)
	{
		KsNode	   *n = (KsNode *) lfirst(lc);

		if (n->node_id == node_id)
			return n->group_id;
	}
	return KS_NO_GROUP;
}

#define group_of_node(n) kingres_shard_ser_group_of_node(n)

/* The work of this transaction reaches shard group "group". */
static void
note_group(int group)
{
	if (group == KS_NO_GROUP)
		return;
	if (first_group == KS_NO_GROUP)
	{
		first_group = group;
		return;
	}
	if (group == first_group)
		return;

	if (kingres_shard_serializable_across_groups == KS_SER_REFUSE)
		ereport(ERROR,
				(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
				 errmsg("a SERIALIZABLE transaction cannot work on more than one shard group (it reached group %d after group %d)",
						group, first_group),
				 errdetail("PostgreSQL detects a serialization anomaly from the reads and writes one node sees, and the nodes of a cluster do not share them, so two such transactions can both commit a result that no serial order gives (write skew across groups)."),
				 errhint("Keep the rows that a rule spans in one shard group, or make every transaction that depends on the rule write one common row; or use a lower isolation level. The setting kingres_shard.serializable_across_groups, now 'refuse', can be changed by a superuser to 'warn' or 'allow'.")));

	if (kingres_shard_serializable_across_groups == KS_SER_WARN && !warned)
	{
		warned = true;
		ereport(WARNING,
				(errcode(ERRCODE_WARNING),
				 errmsg("a SERIALIZABLE transaction reached a second shard group (group %d after group %d): serialization anomalies across groups are not detected",
						group, first_group),
				 errdetail("PostgreSQL detects a serialization anomaly from the reads and writes one node sees, and the nodes of a cluster do not share them, so two such transactions can both commit a result that no serial order gives (write skew across groups). The warning is given once for the transaction."),
				 errhint("Keep the rows that a rule spans in one shard group, or make every transaction that depends on the rule write one common row. Set kingres_shard.serializable_across_groups to 'refuse' to stop such transactions, or to 'allow' to silence this warning.")));
	}
}

/* True when the guard has nothing to do for the work that is about to start.  The mode is latched here, at the first look of a transaction. */
static bool
off(void)
{
	if (!IsolationIsSerializable() || kingres_shard_control_active())
		return true;
	if (latched_mode < 0)
		latched_mode = kingres_shard_serializable_across_groups;
	return latched_mode == KS_SER_ALLOW;
}

int
kingres_shard_ser_xact_mode(void)
{
	if (!IsolationIsSerializable() || kingres_shard_control_active())
		return -1;
	if (latched_mode < 0)
		latched_mode = kingres_shard_serializable_across_groups;
	return latched_mode;
}

void
kingres_shard_ser_note_conn(KsConn *kc)
{
	/* enforce: the group is registered, and gated, where the remote branch begins (kingres_shard_xg_branch_begin), the one place every session of a user statement comes through */
	if (off() || latched_mode == KS_SER_ENFORCE || kc->new_node)
		return;
	note_group(group_of_node(kc->node_id));
}

/* A table of a user that this node holds data of was opened by the statement that starts. */
static void
note_local_tables(QueryDesc *queryDesc)
{
	EState	   *estate = queryDesc->estate;
	const KsCatalog *cat;
	int			i;
	bool		enforce;

	if (estate == NULL || estate->es_relations == NULL || off())
		return;
	enforce = (latched_mode == KS_SER_ENFORCE);
	cat = kingres_shard_catalog();
	if (!cat->present || cat->local_group_id < 0)
		return;

	for (i = 0; i < estate->es_range_table_size; i++)
	{
		Relation	rel = estate->es_relations[i];
		Oid			relid;
		char	   *nsp;
		bool		skip;

		if (rel == NULL)
			continue;
		relid = RelationGetRelid(rel);
		if (relid < FirstNormalObjectId)
			continue;
		if (rel->rd_rel->relkind != RELKIND_RELATION &&
			rel->rd_rel->relkind != RELKIND_PARTITIONED_TABLE &&
			rel->rd_rel->relkind != RELKIND_MATVIEW)
			continue;
		/* a reference table does not count in warn and refuse (ADR 0064); in enforce a read of it is a read of the local group and a write goes to every group (design 6.8) */
		if (!enforce && kingres_shard_lookup_dist_table(relid) != NULL && kingres_shard_lookup_dist_table(relid)->is_reference)
			continue;
		nsp = get_namespace_name(rel->rd_rel->relnamespace);
		skip = nsp == NULL || strcmp(nsp, KINGRES_SHARD_SCHEMA) == 0 ||
			strncmp(nsp, "pg_toast", 8) == 0;
		if (nsp != NULL)
			pfree(nsp);
		if (skip)
			continue;
		if (enforce)
			kingres_shard_xg_reach_local();
		else
			note_group(cat->local_group_id);
		return;
	}
}

static void
ser_executor_start(QueryDesc *queryDesc, int eflags)
{
	/* a transaction that was doomed by a lost gate takes no more statements; every statement marks that a snapshot may exist */
	kingres_shard_xg_statement_start();

	if (prev_ExecutorStart)
		prev_ExecutorStart(queryDesc, eflags);
	else
		standard_ExecutorStart(queryDesc, eflags);

	/* the plan is initialised, so the scans have opened their tables; nothing has run yet, and a cursor counts when it is opened */
	if ((eflags & EXEC_FLAG_EXPLAIN_ONLY) == 0)
		note_local_tables(queryDesc);
}

static void
ser_xact_callback(XactEvent event, void *arg)
{
	switch (event)
	{
		case XACT_EVENT_COMMIT:
		case XACT_EVENT_PARALLEL_COMMIT:
		case XACT_EVENT_PREPARE:
		case XACT_EVENT_ABORT:
		case XACT_EVENT_PARALLEL_ABORT:
			first_group = KS_NO_GROUP;
			warned = false;
			latched_mode = -1;
			break;
		default:
			break;
	}
}

void
kingres_shard_ser_guard_init(void)
{
	/* SUSET: an application cannot lower what the operator set (ADR 0064). */
	DefineCustomEnumVariable("kingres_shard.serializable_across_groups",
							 "What a SERIALIZABLE transaction that works on more than one shard group does.",
							 "allow: nothing. warn: one WARNING for the transaction when its work reaches a second group. refuse: the statement that reaches the second group fails with SQLSTATE 0A000. enforce: a cross-group transaction takes the gate of every group it works on (issue 99). Serialization anomalies across groups are not detected by PostgreSQL in the other modes.",
							 &kingres_shard_serializable_across_groups,
							 KS_SER_WARN,
							 ser_options,
							 PGC_SUSET, 0,
							 NULL, NULL, NULL);
	RegisterXactCallback(ser_xact_callback, NULL);
	kingres_shard_xg_init();
	prev_ExecutorStart = ExecutorStart_hook;
	ExecutorStart_hook = ser_executor_start;
}
