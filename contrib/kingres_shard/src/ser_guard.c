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
#include "nodes/parsenodes.h"
#include "tcop/utility.h"
#include "utils/guc.h"
#include "utils/lsyscache.h"

#include "catalog.h"
#include "kingres_shard.h"
#include "ser_guard.h"

#define KS_SER_SETTING "kingres_shard.serializable_across_groups"

/*
 * "enforce" (issue 99, ADR 0085) is not part of this release.  It is a hidden value of the enum, so that PostgreSQL hands it to the check hook
 * below instead of treating it as an unknown word: an unknown word in postgresql.conf only draws a warning and leaves the default, warn, in force,
 * which is weaker than what was asked for.
 */
#define KS_SER_ENFORCE_ABSENT 3
#define KS_SER_ENFORCE_ABSENT_MSG "the value \"enforce\" of " KS_SER_SETTING " is not available in this release"

int			kingres_shard_serializable_across_groups = KS_SER_WARN;

static const struct config_enum_entry ser_options[] = {
	{"allow", KS_SER_ALLOW, false},
	{"warn", KS_SER_WARN, false},
	{"refuse", KS_SER_REFUSE, false},
	{"enforce", KS_SER_ENFORCE_ABSENT, true},
	{NULL, 0, false}
};

#define KS_NO_GROUP (-1000)

/* The state of the transaction: the first group its work reached, and whether the warning was given. */
static int	first_group = KS_NO_GROUP;
static bool warned = false;

static ExecutorStart_hook_type prev_ExecutorStart = NULL;
static ProcessUtility_hook_type prev_ProcessUtility = NULL;

/* The group of a node, or KS_NO_GROUP when the node is not (or no longer) in the catalog. */
static int
group_of_node(int node_id)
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

/* True when the guard has nothing to do for the work that is about to start. */
static bool
off(void)
{
	return kingres_shard_serializable_across_groups == KS_SER_ALLOW ||
		!IsolationIsSerializable() ||
		kingres_shard_control_active();
}

void
kingres_shard_ser_note_conn(KsConn *kc)
{
	if (off() || kc->new_node)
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

	if (estate == NULL || estate->es_relations == NULL || off())
		return;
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
		if (kingres_shard_lookup_dist_table(relid) != NULL && kingres_shard_lookup_dist_table(relid)->is_reference)
			continue;
		nsp = get_namespace_name(rel->rd_rel->relnamespace);
		skip = nsp == NULL || strcmp(nsp, KINGRES_SHARD_SCHEMA) == 0 ||
			strncmp(nsp, "pg_toast", 8) == 0;
		if (nsp != NULL)
			pfree(nsp);
		if (skip)
			continue;
		note_group(cat->local_group_id);
		return;
	}
}

static void
ser_executor_start(QueryDesc *queryDesc, int eflags)
{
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
			break;
		default:
			break;
	}
}

/*
 * Refuse "enforce" where somebody asks for it now (SET, set_config, ALTER ROLE or DATABASE ... SET, the options of a connection).  A value that was
 * stored before (postgresql.conf, postgresql.auto.conf, the command line, pg_db_role_setting) must not stop a server or lock users out: it becomes
 * refuse, the strictest behaviour there is, with a warning.
 */
static bool
ser_check(int *newval, void **extra, GucSource source)
{
	if (*newval != KS_SER_ENFORCE_ABSENT)
		return true;

	if (source == PGC_S_CLIENT || source >= PGC_S_INTERACTIVE)
	{
		GUC_check_errcode(ERRCODE_FEATURE_NOT_SUPPORTED);
		GUC_check_errmsg(KS_SER_ENFORCE_ABSENT_MSG);
		GUC_check_errhint("Use \"refuse\" to stop SERIALIZABLE transactions that work on more than one shard group.");
		return false;
	}

	*newval = KS_SER_REFUSE;
	/* the configuration files are read again by every process: the postmaster logs it once, the others keep quiet */
	if (!IsUnderPostmaster || source > PGC_S_ARGV)
		ereport(WARNING,
				(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
				 errmsg(KS_SER_ENFORCE_ABSENT_MSG ", \"refuse\" is used instead"),
				 errhint("Remove the value from the configuration, or set it to \"refuse\".")));
	return true;
}

/*
 * ALTER SYSTEM checks a value the way the reading of a file does, so the check hook cannot tell the two apart and would let "enforce" be written to
 * postgresql.auto.conf.
 */
static void
ser_process_utility(PlannedStmt *pstmt, const char *queryString, bool readOnlyTree,
					ProcessUtilityContext context, ParamListInfo params,
					QueryEnvironment *queryEnv, DestReceiver *dest, QueryCompletion *qc)
{
	if (IsA(pstmt->utilityStmt, AlterSystemStmt))
	{
		VariableSetStmt *set = ((AlterSystemStmt *) pstmt->utilityStmt)->setstmt;

		if (set->kind == VAR_SET_VALUE && set->name != NULL && pg_strcasecmp(set->name, KS_SER_SETTING) == 0)
		{
			char	   *value = ExtractSetVariableArgs(set);

			if (value != NULL && pg_strcasecmp(value, "enforce") == 0)
				ereport(ERROR,
						(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
						 errmsg(KS_SER_ENFORCE_ABSENT_MSG),
						 errhint("Use \"refuse\" to stop SERIALIZABLE transactions that work on more than one shard group.")));
		}
	}

	if (prev_ProcessUtility)
		prev_ProcessUtility(pstmt, queryString, readOnlyTree, context, params, queryEnv, dest, qc);
	else
		standard_ProcessUtility(pstmt, queryString, readOnlyTree, context, params, queryEnv, dest, qc);
}

void
kingres_shard_ser_guard_init(void)
{
	/* SUSET: an application cannot lower what the operator set (ADR 0064). */
	DefineCustomEnumVariable(KS_SER_SETTING,
							 "What a SERIALIZABLE transaction that works on more than one shard group does.",
							 "allow: nothing. warn: one WARNING for the transaction when its work reaches a second group. refuse: the statement that reaches the second group fails with SQLSTATE 0A000. Serialization anomalies across groups are not detected by PostgreSQL.",
							 &kingres_shard_serializable_across_groups,
							 KS_SER_WARN,
							 ser_options,
							 PGC_SUSET, 0,
							 ser_check, NULL, NULL);
	RegisterXactCallback(ser_xact_callback, NULL);
	prev_ExecutorStart = ExecutorStart_hook;
	ExecutorStart_hook = ser_executor_start;
	prev_ProcessUtility = ProcessUtility_hook;
	ProcessUtility_hook = ser_process_utility;
}
