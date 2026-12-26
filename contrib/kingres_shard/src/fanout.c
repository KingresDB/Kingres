/*-------------------------------------------------------------------------
 *
 * fanout.c
 *	  The "Kingres Fan-out Write" custom scan.
 *
 * Two kinds of statement are executed on several nodes at once, in the
 * distributed transaction of the session (two-phase commit makes them atomic):
 *
 *	- a write to a reference table (every node holds the whole table), executed
 *	  on every active primary node (design/shard-phase2a.md, section 3);
 *	- an UPDATE or DELETE of a distributed table that is not restricted to one
 *	  bucket and can be shipped whole, executed on every shard group that owns
 *	  buckets of the table (section 6).
 *
 * The planner (planner.c) has already checked that the statement can be
 * shipped (shippable.c) and deparsed it under the transmission modes.  This
 * node runs the text on each target in a fixed order, node after node, the
 * local one through SPI: a fixed order makes concurrent statements take their
 * row locks in the same order on every node, so they cannot deadlock on each
 * other across nodes (a deadlock of several statements in several transactions
 * is for the distributed deadlock detection of phase 5).
 *
 * While the local part runs through SPI the planner hook finds the one-shot mark that
 * the caller armed (kingres_shard_local_part_take()) and plans the statement
 * for this node only; a remote node runs it in a forwarded session, where the same
 * holds.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/fanout.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/parallel.h"
#include "access/xact.h"
#include "catalog/namespace.h"
#include "catalog/pg_type_d.h"
#include "commands/extension.h"
#include "catalog.h"
#include "commands/explain.h"
#include "commands/explain_format.h"
#include "commands/trigger.h"
#include "executor/executor.h"
#include "executor/spi.h"
#include "executor/tuptable.h"
#include "fmgr.h"
#include "miscadmin.h"
#include "nodes/extensible.h"
#include "nodes/makefuncs.h"
#include "nodes/params.h"
#include "parser/parsetree.h"
#include "storage/lmgr.h"
#include "storage/lock.h"
#include "storage/proc.h"
#include "tcop/tcopprot.h"
#include "utils/builtins.h"
#include "utils/guc.h"
#include "utils/inval.h"
#include "utils/lsyscache.h"
#include "utils/memutils.h"
#include "utils/tuplestore.h"
#include "utils/varlena.h"

#include "fanout.h"
#include "forward_auth.h"
#include "kingres_shard.h"
#include "merge.h"
#include "node_conn.h"
#include "ser_guard.h"
#include "placement_check.h"
#include "remote_scan.h"

/* Layout of CustomScan.custom_private: three fields, then (host, port, local) per target. */
#define FO_PRIV_SQL			0
#define FO_PRIV_RETURNS		1
#define FO_PRIV_ALL_ROWS	2
#define FO_PRIV_COLOC		3	/* Integer: colocation group of the table (0: a reference table) */
#define FO_PRIV_PLACEMENT	4	/* String: its placement when the statement was planned */
#define FO_PRIV_KIND		5	/* Integer: FO_KIND_* */
#define FO_PRIV_RELS		6	/* String: "relid:colocation," per relation of a colocated INSERT ... SELECT */
#define FO_PRIV_MERGEINFO	7	/* List (a MERGE, FO_KIND_MERGE*) or Integer 0: see make_merge_info below */
#define FO_PRIV_NLOCKS		8
/* then the lock names, then (host, port, local, group) per target */

/* What the statement is (FO_PRIV_KIND). */
#define FO_KIND_WRITE			0	/* a write to a reference table, an UPDATE or DELETE of a distributed table */
#define FO_KIND_INSERT_SELECT	1	/* a colocated INSERT ... SELECT, shipped whole (design 11.7) */
#define FO_KIND_MERGE			2	/* a colocated MERGE, shipped whole (phase 12, design 7.3) */
#define FO_KIND_MERGE_ROUTED	3	/* a MERGE whose source the origin reads and routes (design 7.4) */
#define FO_KIND_MERGE_REF		4	/* a MERGE into a reference table (M4, M5): the same statement on every node (design 7.5) */
#define FO_KIND_WRITE_JOIN		5	/* an UPDATE ... FROM or DELETE ... USING of a distributed table, shipped whole (write_from.c) */
#define FO_KIND_WRITE_JOIN_ROUTED	6	/* the same, the read side read here and sent to the groups (write_from.c) */

/* A write to a distributed table that every group runs, and whose relations are checked again when it starts. */
#define FO_IS_DIST_WRITE(k) ((k) == FO_KIND_INSERT_SELECT || (k) == FO_KIND_MERGE || (k) == FO_KIND_MERGE_ROUTED || \
							 (k) == FO_KIND_WRITE_JOIN || (k) == FO_KIND_WRITE_JOIN_ROUTED)
#define FO_IS_WRITE_JOIN(k) ((k) == FO_KIND_WRITE_JOIN || (k) == FO_KIND_WRITE_JOIN_ROUTED)
#define FO_IS_MERGE(k) ((k) == FO_KIND_MERGE || (k) == FO_KIND_MERGE_ROUTED)
/* the points merge_before_first_group, merge_between_groups and merge_before_commit fire for every MERGE that goes to several nodes */
#define FO_FIRES_MERGE_POINTS(k) (FO_IS_MERGE(k) || (k) == FO_KIND_MERGE_REF)

/* The list of FO_PRIV_MERGEINFO: the SELECT that reads the source, the shipped columns, the first array parameter, whether a group is never skipped. */
#define FO_MI_SOURCE_SQL	0
#define FO_MI_NCOLS			1
#define FO_MI_FIRST_PARAM	2
#define FO_MI_NO_SKIP		3
#define FO_MI_BROADCAST		4	/* an UPDATE ... FROM with no key to route by: every group gets every row (only in the list of a FO_IS_WRITE_JOIN kind) */

/*
 * The mark of the local part that is about to run through SPI (design 4.4, review P2B-01).
 * It is a one-shot flag held in this backend's memory, set by the caller right before
 * SPI_execute_with_args and cleared when that call ends, and consumed by the first call of
 * the planner hook that follows (kingres_shard_local_part_take, called at the entry of the
 * hook: SPI plans the statement before it runs anything, so no statement of a function that
 * the local part calls can be planned first).  Nothing about it is in the text of the
 * statement, so no error context, no current_query, no log line carries it, and SQL code
 * cannot hand it to a statement of its own.  The text is compared as a second condition: the
 * statement that consumes the flag must be the one that was armed.
 */
static bool local_part_armed = false;
static const char *local_part_text = NULL;
static bool local_part_window = false;	/* planned once, not yet started: a second planning of the text is a replan */

/*
 * How many local parts of a fanned-out reference-table write are running in
 * this backend.  The statements those run (the actions of foreign keys, and
 * whatever else the write fires) are part of the write that every node runs
 * for itself, so they act on this node's copy only.
 */
static int	refwrite_local_depth = 0;

static ExecutorStart_hook_type prev_ExecutorStart = NULL;

static void fo_executor_start(QueryDesc *queryDesc, int eflags);

typedef struct KsFanoutState
{
	CustomScanState css;
	char	   *sql;
	bool		returns_rows;
	bool		all_rows;
	int			colocation_id;	/* of the table, 0 for a reference table */
	int64		plan_placement;	/* its placement when the targets were chosen */
	int			kind;			/* FO_KIND_* */
	char	   *rels;			/* FO_IS_DIST_WRITE: the relations and what they were when planned */
	List	   *mergeinfo;		/* FO_KIND_MERGE_ROUTED: FO_MI_* */
	List	   *targets;		/* of KsFanTarget * */
	List	   *locknames;		/* reference tables to lock on every node first */
	bool		done;
	bool		counted;
	uint64		processed;
	int			ncols;
	Tuplestorestate *rows;
	MemoryContext rowcxt;
	FmgrInfo   *infuncs;
	Oid		   *typioparams;
} KsFanoutState;

static Node *fo_create_scan_state(CustomScan *cscan);
static void fo_begin_scan(CustomScanState *node, EState *estate, int eflags);
static TupleTableSlot *fo_exec_scan(CustomScanState *node);
static void fo_end_scan(CustomScanState *node);
static void fo_rescan(CustomScanState *node);
static void fo_explain_scan(CustomScanState *node, List *ancestors,
							ExplainState *es);

static const CustomScanMethods fo_scan_methods = {
	.CustomName = "Kingres Fan-out Write",
	.CreateCustomScanState = fo_create_scan_state
};

static const CustomExecMethods fo_exec_methods = {
	.CustomName = "Kingres Fan-out Write",
	.BeginCustomScan = fo_begin_scan,
	.ExecCustomScan = fo_exec_scan,
	.EndCustomScan = fo_end_scan,
	.ReScanCustomScan = fo_rescan,
	.ExplainCustomScan = fo_explain_scan
};

void
kingres_shard_fanout_init(void)
{
	RegisterCustomScanMethods(&fo_scan_methods);
	prev_ExecutorStart = ExecutorStart_hook;
	ExecutorStart_hook = fo_executor_start;
}

/*
 * Consume the mark of a local part: true when this call of the planner hook is the
 * one that plans the statement that the caller armed.  The flag is cleared by the first
 * call whatever the answer is, so a statement planned while the hook runs (a function
 * called during constant folding, a catalog load) never sees it.  The planner hook calls it
 * at its entry and acts on the answer after its analysis and after the partition lists were
 * made as new as the catalog (planner.c).
 */
bool
kingres_shard_local_part_take(const char *query_string)
{
	bool		match = query_string != NULL && local_part_text != NULL &&
		strcmp(query_string, local_part_text) == 0;
	bool		ok = local_part_armed && match;

	local_part_armed = false;
	if (ok)
		local_part_window = true;
	else if (match && local_part_window)
	{
		/*
		 * The statement of the local part is planned a second time before it started to run: a plan that
		 * was invalidated while SPI had it.  That plan would be the plan of a statement of this session, which
		 * acts on the other groups too, so it is refused (review P2B-01; no path of SPI does this today:
		 * a one-shot plan is planned once and a cursor's plan is built once, see t/131).  A statement that
		 * the local part runs after it started (a function of a CHECK that replays the text) comes after
		 * ExecutorStart, which closes the window, and is planned and routed as any statement.
		 */
		ereport(ERROR,
				(errcode(ERRCODE_KINGRES_STALE_MAP),
				 errmsg("the statement of this node's own shard group was planned again while it started"),
				 errhint("Repeat the statement.")));
	}
	return ok;
}

/* Arm the mark for the statement text that SPI is about to plan; disarm it when the call ends. */
static void
local_part_arm(const char *sql)
{
	local_part_text = sql;
	local_part_armed = true;
}

static void
local_part_disarm(void)
{
	local_part_window = false;
	local_part_armed = false;
	local_part_text = NULL;
}

/*
 * kingres_shard_spi_local_part
 *
 * Run a statement through SPI (the caller has connected) as the local part of a statement
 * that another code path of this node has already routed: the planner hook plans it for
 * this node only (the one-shot mark above).  The batch sender uses
 * it for the batch of the origin's own group (batch_sender.c).  Returns what
 * SPI_execute_with_args returns.
 */
int
kingres_shard_spi_local_part(const char *sql, int nargs, Oid *argtypes, Datum *values,
							 const char *nulls)
{
	int			ret;

	PG_TRY();
	{
		local_part_arm(sql);
		ret = SPI_execute_with_args(sql, nargs, argtypes, values, nulls, false, 0);
	}
	PG_FINALLY();
	{
		local_part_disarm();
	}
	PG_END_TRY();
	return ret;
}

/*
 * kingres_shard_spi_local_part_cursor
 *
 * The same, as a read-only cursor that is read in batches later (the fragment scan of
 * fragment_scan.c, design 4.4).  The caller has connected to SPI; the cursor outlives the
 * connection.  The mark is armed for the planning of the statement only; the caller checks that
 * the plan holds no scan of this extension, because a plan that was invalidated and made again
 * while the cursor opened is planned without the mark (the one-shot flag is consumed by the first
 * call of the planner hook).
 */
Portal
kingres_shard_spi_local_part_cursor(const char *sql, int nargs, Oid *argtypes, Datum *values,
									const char *nulls)
{
	Portal		portal;

	PG_TRY();
	{
		local_part_arm(sql);
		portal = SPI_cursor_open_with_args(NULL, sql, nargs, argtypes, values, nulls, true,
										   CURSOR_OPT_NO_SCROLL);
	}
	PG_FINALLY();
	{
		local_part_disarm();
	}
	PG_END_TRY();
	if (portal == NULL)
		elog(ERROR, "could not open the cursor of this node's own part of a statement");
	return portal;
}

/*
 * True when the statement of the top-level query text of this backend is the
 * fragment of a reference-table write that another node runs on every node.
 */
static bool
in_refwrite_fragment(void)
{
	return kingres_shard_session_forwarded() && debug_query_string != NULL &&
		strncmp(debug_query_string, KS_REFWRITE_MARKER, strlen(KS_REFWRITE_MARKER)) == 0;
}

/*
 * kingres_shard_refuse_replica_role
 *
 * session_replication_role = replica (or local) is a superuser's way to switch
 * off the triggers of a session, the actions of foreign keys among them.  The
 * session's value is not sent to the other nodes (a remote session has the
 * default role), so a write that runs on several nodes would skip the triggers
 * here and run them there: the copies of a reference table would differ, and a
 * distributed table would enforce its foreign keys for the rows of some groups
 * only (review finding S6-04).  Such a write is refused; a superuser who really
 * wants the role repeats the statement by hand on each node with
 * kingres_shard.enable_routing = off.
 */
void
kingres_shard_refuse_replica_role(const char *what)
{
	if (SessionReplicationRole == SESSION_REPLICATION_ROLE_ORIGIN)
		return;
	ereport(ERROR,
			(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
			 errmsg("%s cannot be written while session_replication_role is \"%s\"",
					what,
					SessionReplicationRole == SESSION_REPLICATION_ROLE_REPLICA ? "replica" : "local"),
			 errdetail("The setting switches off triggers and the actions of foreign keys in this session only; the other nodes run the write with the role \"origin\", so the copies or the enforcement would differ."),
			 errhint("Set session_replication_role to \"origin\", or run the statement by hand on each node with kingres_shard.enable_routing = off.")));
}

/*
 * The shape of the statements that the triggers of foreign keys run
 * (ri_triggers.c): a check that reads one table by the key ("SELECT 1 FROM x
 * WHERE $1 = col FOR KEY SHARE OF x"), or an action on the referencing table
 * ("DELETE FROM x WHERE $1 = col", "UPDATE x SET col = ... WHERE $1 = col"):
 * one table, no join, no subquery, no aggregate, no set operation.  The text of
 * the statement is not looked at: PostgreSQL leaves ONLY out when the table is
 * partitioned, which every distributed table is (review finding S6-01), and any
 * text can be written by a user.
 */
static bool
ri_shape_ok(Query *parse)
{
	RangeTblEntry *rte;

	if (parse->commandType != CMD_SELECT && parse->commandType != CMD_UPDATE &&
		parse->commandType != CMD_DELETE)
		return false;
	if (parse->cteList != NIL || parse->setOperations != NULL ||
		parse->groupClause != NIL || parse->hasAggs || parse->hasWindowFuncs ||
		parse->hasSubLinks || parse->hasTargetSRFs || parse->distinctClause != NIL ||
		parse->sortClause != NIL || parse->limitCount != NULL ||
		parse->limitOffset != NULL || parse->returningList != NIL ||
		parse->onConflict != NULL)
		return false;
	if (list_length(parse->rtable) != 1 || list_length(parse->rowMarks) > 1)
		return false;
	rte = linitial_node(RangeTblEntry, parse->rtable);
	if (rte->rtekind != RTE_RELATION)
		return false;
	if (parse->jointree == NULL || list_length(parse->jointree->fromlist) != 1)
		return false;
	return true;
}

/*
 * kingres_shard_in_ri_action
 *
 * True for a statement planned by a trigger of a foreign key, which must run on
 * this node's rows only.
 *
 * How it is known (review finding S6-01).  ri_triggers.c plans and runs every
 * one of its statements with the security restriction SECURITY_NOFORCE_RLS set
 * (ri_PlanCheck and ri_PerformCheck, and the fast path of PostgreSQL 19), and
 * nothing else does.  The restriction is a flag of the backend that C code sets:
 * no SQL statement, function or SET command of a user can set it, so a user
 * cannot make a statement of his own look like one, as he could with a rule
 * about its text.  The statement must also have the shape above.  What remains
 * is code that PostgreSQL itself runs inside such a statement: the default
 * expression of a SET DEFAULT action, the check constraints of the referencing
 * table, the equality operator of a key type.  A function of that kind that
 * runs a statement of the shape above gets that one statement planned for this
 * node's rows; the executor check of fo_executor_start still guards the
 * reference tables, so it cannot write a copy that the others do not have.
 *
 * Why this node's rows are right.  A write to a reference table runs on every
 * node (fo_executor_start refuses any other way), so every node fires the
 * triggers of the foreign keys that point at the table, and each node's
 * statement on a distributed referencing table sees the buckets this node owns:
 * together the nodes see every row, once.  A check that finds a referencing row
 * on any node fails the statement there, which fails the distributed
 * transaction; an action (CASCADE, SET NULL, SET DEFAULT) changes the rows of
 * every group, each node those of its own, in the same transaction.  A deferred
 * check runs on each node when that node prepares.  The checks that the rows of
 * a distributed table make against a reference table read this node's copy,
 * which is complete.  The same holds for a key between two colocated
 * distributed tables on the distribution column: the referencing row is in the
 * bucket of the referenced one, which is on this node.
 */
bool
kingres_shard_in_ri_action(Query *parse)
{
	return InNoForceRLSOperation() && ri_shape_ok(parse);
}

/*
 * fo_executor_start
 *
 * The rule of reference tables: every copy is written, or none.  Whatever path
 * a write takes (a function called by a statement, a trigger, a rule, a cached
 * plan, a statement that runs for another node), the planner hook is not
 * always the one that decides: a plan can be older than the table's being a
 * reference table, and a function that a routed statement calls runs on
 * another node, in a session that never fans a write out.  So the decision is
 * checked where it cannot be bypassed, when a plan that modifies a table starts
 * to run (review findings S3-01 and S3-02).  A modification of a reference
 * table is allowed only
 *
 *	- in the local part of a write this node fanned out (refwrite_local_depth),
 *	  or in a session another node opened to run its fragment of such a write
 *	  (the marker that begins the statement text), where each node does its
 *	  own part;
 *	- when the cluster has a single shard group and the session is not
 *	  forwarded: there is no other copy;
 *	- when routing is switched off (superuser, by hand), or while the extension
 *	  is created.
 *
 * Everything else fails before the first row is changed.  A plan of a
 * statement that fans the write out has no ModifyTable node (it is a custom
 * scan that runs the statement on the nodes), so it never gets here.
 */
static void
fo_executor_start(QueryDesc *queryDesc, int eflags)
{
	PlannedStmt *pstmt = queryDesc->plannedstmt;
	List	   *result_rels = ks_result_relations(pstmt);

	local_part_window = false;

	if (result_rels != NIL && !(eflags & EXEC_FLAG_EXPLAIN_ONLY) &&
		kingres_shard_enable_routing && !creating_extension &&
		refwrite_local_depth == 0 && !IsParallelWorker() && !in_refwrite_fragment())
	{
		const KsCatalog *cat = kingres_shard_catalog();
		ListCell   *lc;

		if (cat->present && cat->dist_tables != NULL && cat->ndist_tables > 0 &&
			(cat->ngroups > 1 || kingres_shard_session_forwarded()))
		{
			foreach(lc, result_rels)
			{
				RangeTblEntry *rte = rt_fetch(lfirst_int(lc), pstmt->rtable);
				KsDistTable *dt;

				if (rte->rtekind != RTE_RELATION)
					continue;
				dt = hash_search(cat->dist_tables, &rte->relid, HASH_FIND, NULL);
				if (dt == NULL)
					continue;
				if (!kingres_shard_session_forwarded())
					kingres_shard_refuse_replica_role(dt->is_reference ? "a reference table" :
													  "a distributed table");
				if (!dt->is_reference)
					continue;
				if (kingres_shard_session_forwarded())
					ereport(ERROR,
							(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
							 errmsg("reference table \"%s\" cannot be written from a statement that is run for another node",
									get_rel_name(rte->relid)),
							 errdetail("A function, trigger or rule that a routed statement runs on this node would change this node's copy only, and the copies of a reference table must stay equal."),
							 errhint("Run the write to the reference table as a statement of its own, from the session that started the work.")));
				ereport(ERROR,
						(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
						 errmsg("reference table \"%s\" cannot be written by this plan, which would change this node's copy only",
								get_rel_name(rte->relid)),
						 errdetail("The plan was made before the table became a reference table or before the cluster had several nodes."),
						 errhint("Repeat the statement; it is planned again.")));
			}
		}
	}
	if (prev_ExecutorStart)
		prev_ExecutorStart(queryDesc, eflags);
	else
		standard_ExecutorStart(queryDesc, eflags);
}

/* "relid:colocation," for each relation, the colocation 0 for a reference table. */
static char *
relations_signature(List *relids)
{
	StringInfoData buf;
	ListCell   *lc;

	initStringInfo(&buf);
	foreach(lc, relids)
	{
		const KsDistTable *dt = kingres_shard_lookup_dist_table(lfirst_oid(lc));

		appendStringInfo(&buf, "%u:%d,", lfirst_oid(lc),
						 (dt == NULL) ? -1 : (dt->is_reference ? 0 : dt->colocation_id));
	}
	return buf.data;
}

static PlannedStmt *make_fanout_plan(Query *parse, char *sql, List *targets, bool all_rows,
									 List *relids, List *locknames, int kind, int64 place,
									 List *mergeinfo);

PlannedStmt *
kingres_shard_make_fanout_plan(Query *parse, char *sql, List *targets,
								bool all_rows, List *relids, List *locknames)
{
	return make_fanout_plan(parse, sql, targets, all_rows, relids, locknames, FO_KIND_WRITE, 0, NIL);
}

PlannedStmt *
kingres_shard_make_fanout_plan_shipped(Query *parse, char *sql, List *targets, List *relids, List *locknames,
									   List *mergeinfo)
{
	return make_fanout_plan(parse, sql, targets, false, relids, locknames, FO_KIND_MERGE_REF, 0, mergeinfo);
}

/*
 * The plan of a MERGE that every group runs (design 7): colocated when mergeinfo is NIL, else the
 * source is read here and routed (mergeinfo: the SELECT that reads it, the number of shipped
 * columns, the number of the first array parameter, whether no group may be skipped).
 */
PlannedStmt *
kingres_shard_make_merge_plan(Query *parse, char *sql, List *targets, int64 place, List *relids,
							  List *mergeinfo)
{
	return make_fanout_plan(parse, sql, targets, true, relids, NIL,
							mergeinfo == NIL ? FO_KIND_MERGE : FO_KIND_MERGE_ROUTED, place, mergeinfo);
}

/*
 * The plan of an UPDATE ... FROM or DELETE ... USING of a distributed table (write_from.c): colocated when mergeinfo is NIL
 * (every group runs the text over its own buckets), else the read side is read here and routed or sent whole to every group
 * (mergeinfo: the SELECT that reads it, the number of shipped columns, the number of the first array parameter, 0, whether
 * every group gets every row).
 */
PlannedStmt *
kingres_shard_make_write_join_plan(Query *parse, char *sql, List *targets, int64 place, List *relids,
								   List *mergeinfo)
{
	return make_fanout_plan(parse, sql, targets, true, relids, NIL,
							mergeinfo == NIL ? FO_KIND_WRITE_JOIN : FO_KIND_WRITE_JOIN_ROUTED, place, mergeinfo);
}

/*
 * The plan of a colocated INSERT ... SELECT that every group runs whole (11.7).  `place` is the
 * placement number the statement was decided with (the text carries it too); `relids` are the
 * relations of the statement, of which the plan remembers what each was.
 */
PlannedStmt *
kingres_shard_make_insert_select_plan(Query *parse, char *sql, List *targets, int64 place,
									  List *relids)
{
	return make_fanout_plan(parse, sql, targets, true, relids, NIL, FO_KIND_INSERT_SELECT, place, NIL);
}

static PlannedStmt *
make_fanout_plan(Query *parse, char *sql, List *targets, bool all_rows, List *relids,
				 List *locknames, int kind, int64 place, List *mergeinfo)
{
	bool		returns_rows = (parse->returningList != NIL);
	List	   *private;
	ListCell   *lc;
	CustomScan *cscan;
	int			colocation_id = 0;

	/* The colocation group of the distributed table the statement writes (none for a reference table). */
	foreach(lc, relids)
	{
		const KsDistTable *dt = kingres_shard_lookup_dist_table(lfirst_oid(lc));

		if (dt != NULL && !dt->is_reference)
		{
			colocation_id = dt->colocation_id;
			break;
		}
	}

	private = list_make3(makeString(sql), makeInteger(returns_rows ? 1 : 0),
						 makeInteger(all_rows ? 1 : 0));
	private = lappend(private, makeInteger(colocation_id));
	private = lappend(private, makeString(psprintf(INT64_FORMAT,
												   place != 0 ? place :
												   kingres_shard_placement_hash(kingres_shard_lookup_colocation(colocation_id)))));
	private = lappend(private, makeInteger(kind));
	private = lappend(private, makeString(FO_IS_DIST_WRITE(kind) ? relations_signature(relids) : ""));
	private = lappend(private, mergeinfo != NIL ? (Node *) mergeinfo : (Node *) makeInteger(0));
	private = lappend(private, makeInteger(list_length(locknames)));
	foreach(lc, locknames)
		private = lappend(private, makeString(pstrdup((char *) lfirst(lc))));
	foreach(lc, targets)
	{
		KsFanTarget *t = (KsFanTarget *) lfirst(lc);

		private = lappend(private, makeString(pstrdup(t->host)));
		private = lappend(private, makeInteger(t->port));
		private = lappend(private, makeInteger(t->is_local ? 1 : 0));
		private = lappend(private, makeInteger(t->group_id));
	}
	cscan = kingres_shard_build_scan(parse, private, returns_rows);
	cscan->methods = &fo_scan_methods;
	return kingres_shard_wrap_plan(parse, cscan, relids, returns_rows);
}

/* the targets in ascending group id: the order every gate path takes the gates in (issue 99, review finding L2) */
static int
compare_target_groups(const ListCell *a, const ListCell *b)
{
	return ((KsFanTarget *) lfirst(a))->group_id - ((KsFanTarget *) lfirst(b))->group_id;
}

static Node *
fo_create_scan_state(CustomScan *cscan)
{
	KsFanoutState *s = palloc0(sizeof(KsFanoutState));
	List	   *p = cscan->custom_private;
	int			i;
	int			nlocks;

	NodeSetTag(&s->css, T_CustomScanState);
	s->css.methods = &fo_exec_methods;
	s->css.slotOps = &TTSOpsMinimalTuple;

	s->sql = pstrdup(strVal(list_nth(p, FO_PRIV_SQL)));
	s->returns_rows = intVal(list_nth(p, FO_PRIV_RETURNS)) != 0;
	s->all_rows = intVal(list_nth(p, FO_PRIV_ALL_ROWS)) != 0;
	s->colocation_id = intVal(list_nth(p, FO_PRIV_COLOC));
	s->plan_placement = pg_strtoint64(strVal(list_nth(p, FO_PRIV_PLACEMENT)));
	s->kind = intVal(list_nth(p, FO_PRIV_KIND));
	s->rels = pstrdup(strVal(list_nth(p, FO_PRIV_RELS)));
	if (IsA(list_nth(p, FO_PRIV_MERGEINFO), List))
		s->mergeinfo = (List *) list_nth(p, FO_PRIV_MERGEINFO);
	nlocks = intVal(list_nth(p, FO_PRIV_NLOCKS));
	for (i = 0; i < nlocks; i++)
		s->locknames = lappend(s->locknames, pstrdup(strVal(list_nth(p, FO_PRIV_NLOCKS + 1 + i))));
	for (i = FO_PRIV_NLOCKS + 1 + nlocks; i + 3 < list_length(p); i += 4)
	{
		KsFanTarget *t = palloc0(sizeof(KsFanTarget));

		t->host = pstrdup(strVal(list_nth(p, i)));
		t->port = intVal(list_nth(p, i + 1));
		t->is_local = intVal(list_nth(p, i + 2)) != 0;
		t->group_id = intVal(list_nth(p, i + 3));
		s->targets = lappend(s->targets, t);
	}
	list_sort(s->targets, compare_target_groups);
	return (Node *) s;
}

/*
 * A cached or generic plan of a colocated INSERT ... SELECT was decided for relations that were
 * what they were when it was made (design 10.4): the target and the sources distributed in the
 * colocation group of the plan, the others reference tables.  Every change of the catalog
 * invalidates the plan through the relation cache, and this is the second defence, which holds
 * when an invalidation was missed: a table that became a reference table, a local table, or
 * another group's, makes the plan wrong, and nothing has been sent yet.
 */
static void
check_relations_unchanged(KsFanoutState *s)
{
	char	   *p = s->rels;

	while (*p != '\0')
	{
		char	   *end;
		Oid			relid = (Oid) strtoul(p, &end, 10);
		int			coloc;
		const KsDistTable *dt;
		int			now;

		if (*end != ':')
			elog(ERROR, "malformed relation list in the plan of a colocated INSERT ... SELECT");
		coloc = (int) strtol(end + 1, &end, 10);
		if (*end != ',')
			elog(ERROR, "malformed relation list in the plan of a colocated INSERT ... SELECT");
		p = end + 1;

		dt = kingres_shard_lookup_dist_table(relid);
		now = (dt == NULL) ? -1 : (dt->is_reference ? 0 : dt->colocation_id);
		if (now != coloc)
			ereport(ERROR,
					(errcode(ERRCODE_KINGRES_STALE_MAP),
					 errmsg("table \"%s\" is no longer what it was when this INSERT ... SELECT was planned",
							get_rel_name(relid) ? get_rel_name(relid) : "(dropped)"),
					 errdetail("The plan ships the statement whole to every shard group, which is right only while the tables keep their colocation group."),
					 errhint("Repeat the statement; it is planned again.")));
	}
}

static void
fo_begin_scan(CustomScanState *node, EState *estate, int eflags)
{
	KsFanoutState *s = (KsFanoutState *) node;
	TupleDesc	tupdesc;
	int			i;

	if (eflags & EXEC_FLAG_EXPLAIN_ONLY)
		return;
	if (IsParallelWorker())
		ereport(ERROR,
				(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
				 errmsg("a write to several nodes cannot run in a parallel worker"),
				 errhint("Mark the function that runs the statement PARALLEL RESTRICTED or PARALLEL UNSAFE.")));
	if (XactReadOnly)
		ereport(ERROR,
				(errcode(ERRCODE_READ_ONLY_SQL_TRANSACTION),
				 errmsg("cannot execute a write statement in a read-only transaction")));
	kingres_shard_refuse_replica_role(s->colocation_id == 0 ?
									  "a reference table" : "a distributed table on several shard groups");
	if (FO_IS_DIST_WRITE(s->kind))
	{
		/* the window of the defence against a plan whose relations changed (P2D-02) */
		if (!FO_IS_MERGE(s->kind))
			kingres_shard_fault_point("insel_before_rels_check");
		check_relations_unchanged(s);
	}

	tupdesc = node->ss.ss_ScanTupleSlot->tts_tupleDescriptor;
	s->ncols = tupdesc->natts;
	s->infuncs = palloc0(sizeof(FmgrInfo) * Max(s->ncols, 1));
	s->typioparams = palloc0(sizeof(Oid) * Max(s->ncols, 1));
	for (i = 0; i < s->ncols; i++)
	{
		Oid			infunc;

		getTypeInputInfo(TupleDescAttr(tupdesc, i)->atttypid, &infunc,
						 &s->typioparams[i]);
		fmgr_info(infunc, &s->infuncs[i]);
	}
}

/* Rows of a remote result into the tuplestore; the result is cleared. */
static void
store_remote_rows(KsFanoutState *s, PGresult *res)
{
	TupleDesc	tupdesc = s->css.ss.ss_ScanTupleSlot->tts_tupleDescriptor;
	Datum	   *values = palloc(sizeof(Datum) * Max(s->ncols, 1));
	bool	   *nulls = palloc(sizeof(bool) * Max(s->ncols, 1));

	PG_TRY();
	{
		int			ntup = PQntuples(res);
		int			i;
		int			j;

		if (PQnfields(res) != s->ncols)
			ereport(ERROR,
					(errcode(ERRCODE_DATA_EXCEPTION),
					 errmsg("remote node returned %d columns, expected %d",
							PQnfields(res), s->ncols)));
		for (i = 0; i < ntup; i++)
		{
			MemoryContext old;

			MemoryContextReset(s->rowcxt);
			old = MemoryContextSwitchTo(s->rowcxt);
			for (j = 0; j < s->ncols; j++)
			{
				if (PQgetisnull(res, i, j))
				{
					values[j] = (Datum) 0;
					nulls[j] = true;
				}
				else
				{
					nulls[j] = false;
					values[j] = InputFunctionCall(&s->infuncs[j],
												  PQgetvalue(res, i, j),
												  s->typioparams[j],
												  TupleDescAttr(tupdesc, j)->atttypmod);
				}
			}
			MemoryContextSwitchTo(old);
			tuplestore_putvalues(s->rows, tupdesc, values, nulls);
		}
	}
	PG_FINALLY();
	{
		PQclear(res);
	}
	PG_END_TRY();
}

/*
 * Run the statement on this node through SPI, with the planner told that the
 * statement is already the local part of a fanned-out one.  The rows are kept
 * when keep_rows; the number of rows affected is returned.
 */
/*
 * nkeep >= 0: a shipped MERGE source numbers its arrays after the last parameter the text uses, so only that
 * many parameters go along (review P12M-01: a declared but unused parameter must not shift the arrays).
 */
static uint64
run_local(KsFanoutState *s, ParamListInfo params, bool keep_rows, int nextra, const char **extra, int nkeep)
{
	int			n = (params && params->numParams > nkeep && nkeep >= 0) ? nkeep : (params ? params->numParams : 0);
	Oid		   *argtypes = palloc(sizeof(Oid) * Max(n + nextra, 1));
	Datum	   *values = palloc(sizeof(Datum) * Max(n + nextra, 1));
	char	   *nulls = palloc(Max(n + nextra, 1));
	int			i;
	int			ret;
	int			nest;
	uint64		processed;

	/* the arrays of a routed source (text[] in text form) follow the parameters of the statement */
	if (nextra > 0)
	{
		FmgrInfo	finfo;
		Oid			infunc;
		Oid			ioparam;

		getTypeInputInfo(TEXTARRAYOID, &infunc, &ioparam);
		fmgr_info(infunc, &finfo);
		for (i = 0; i < nextra; i++)
		{
			argtypes[n + i] = TEXTARRAYOID;
			values[n + i] = InputFunctionCall(&finfo, unconstify(char *, extra[i]), ioparam, -1);
			nulls[n + i] = ' ';
		}
	}

	for (i = 0; i < n; i++)
	{
		ParamExternData *prm;
		ParamExternData workspace;

		if (params->paramFetch != NULL)
			prm = params->paramFetch(params, i + 1, false, &workspace);
		else
			prm = &params->params[i];
		argtypes[i] = OidIsValid(prm->ptype) ? prm->ptype : TEXTOID;
		values[i] = prm->value;
		nulls[i] = (prm->isnull || !OidIsValid(prm->ptype)) ? 'n' : ' ';
	}

	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	nest = kingres_shard_set_transmission_modes();
	if (!s->all_rows)
		refwrite_local_depth++;
	PG_TRY();
	{
		local_part_arm(s->sql);
		ret = SPI_execute_with_args(s->sql, n + nextra, argtypes, values, nulls, false, 0);
	}
	PG_FINALLY();
	{
		local_part_disarm();
		if (!s->all_rows)
			refwrite_local_depth--;
	}
	PG_END_TRY();
	kingres_shard_reset_transmission_modes(nest);
	if (ret < 0)
		elog(ERROR, "local part of a fanned-out statement failed (%d)", ret);

	processed = SPI_processed;
	if (keep_rows && s->returns_rows)
	{
		uint64		k;

		if (SPI_tuptable == NULL || SPI_tuptable->tupdesc->natts != s->ncols)
			elog(ERROR, "unexpected result shape of a fanned-out statement");
		for (k = 0; k < SPI_processed; k++)
			tuplestore_puttuple(s->rows, SPI_tuptable->vals[k]);
	}
	SPI_finish();
	return processed;
}

static int
compare_node_ids(const ListCell *a, const ListCell *b)
{
	return ((KsNode *) lfirst(a))->node_id - ((KsNode *) lfirst(b))->node_id;
}

static int
compare_names(const ListCell *a, const ListCell *b)
{
	return strcmp((char *) lfirst(a), (char *) lfirst(b));
}

/* The active primary nodes of the catalog, in node id order. */
static List *
active_primaries(const KsCatalog *cat)
{
	List	   *result = NIL;
	ListCell   *lc;

	foreach(lc, cat->nodes)
	{
		KsNode	   *n = (KsNode *) lfirst(lc);

		if (n->is_active && n->is_primary)
			result = lappend(result, n);
	}
	list_sort(result, compare_node_ids);
	return result;
}

/*
 * kingres_shard_lock_all_reference_tables
 *
 * For add_node() (review finding S2-07): take, on every active primary node
 * and for every reference table, the lock that writers of the table take (see
 * lock_reference_tables), so that the copies made on the new node include
 * every committed write and a writer that has planned its statement with the
 * old list of nodes waits until the registration is committed (and then finds
 * that the list changed, see check_node_set).  Held to the end of the
 * transaction.
 */
void
kingres_shard_lock_all_reference_tables(void)
{
	const KsCatalog *cat = kingres_shard_catalog();
	List	   *names = NIL;
	List	   *nodes;
	ListCell   *lc;
	HASH_SEQ_STATUS scan;
	KsDistTable *dt;

	if (cat->dist_tables == NULL)
		return;
	hash_seq_init(&scan, cat->dist_tables);
	while ((dt = (KsDistTable *) hash_seq_search(&scan)) != NULL)
	{
		if (dt->is_reference)
			names = lappend(names,
							quote_qualified_identifier(get_namespace_name(get_rel_namespace(dt->relid)),
													   get_rel_name(dt->relid)));
	}
	if (names == NIL)
		return;
	list_sort(names, compare_names);
	nodes = active_primaries(cat);
	foreach(lc, nodes)
	{
		KsNode	   *n = (KsNode *) lfirst(lc);
		ListCell   *lc2;

		if (n->node_id == cat->local_node_id)
		{
			foreach(lc2, names)
				kingres_shard_lock_reference_table((char *) lfirst(lc2));
		}
		else
		{
			KsConn	   *kc = kingres_shard_get_conn(n->host, n->port, false, NULL);

			kingres_shard_begin_write_xact(kc);
			foreach(lc2, names)
				PQclear(kingres_shard_exec(kc, kingres_shard_refwrite_lock_sql((char *) lfirst(lc2))));
		}
	}
}

/*
 * After the locks of a reference-table write are held, the nodes the statement
 * was planned for must still be the nodes of the cluster: if an add_node()
 * committed while the statement waited, a write to the old list would miss the
 * new node.
 */
static void
check_node_set(KsFanoutState *s)
{
	List	   *current = active_primaries(kingres_shard_catalog());
	ListCell   *lc;
	bool		same = (list_length(current) == list_length(s->targets));

	foreach(lc, current)
	{
		KsNode	   *n = (KsNode *) lfirst(lc);
		ListCell   *lc2;
		bool		found = false;

		foreach(lc2, s->targets)
		{
			KsFanTarget *t = (KsFanTarget *) lfirst(lc2);

			if (t->port == n->port && strcmp(t->host, n->host) == 0)
				found = true;
		}
		if (!found)
			same = false;
	}
	if (!same)
		ereport(ERROR,
				(errcode(ERRCODE_KINGRES_STALE_MAP),
				 errmsg("the set of nodes changed while a write to a reference table waited"),
				 errhint("Repeat the statement.")));
}

/*
 * The context of the error that ends a wait for the lock (lock_timeout, the
 * deadlock detector, a cancel): which table the writer waited for, and what
 * can hold it.
 */
static void
lock_wait_error_context(void *arg)
{
	errcontext("while waiting for the writer lock of reference table \"%s\", which another writer (possibly a prepared transaction that waits for its origin) holds on this node",
			   (const char *) arg);
}

/*
 * kingres_shard_lock_reference_table
 *
 * Make a writer of the reference table named by the qualified name wait for
 * the other writers of it, on this node, until the end of the transaction.
 *
 * The lock is a heavyweight lock on an object of a class of its own
 * (KS_REFWRITE_LOCK_CLASS, which no catalog has) and the OID of the table on
 * this node.  No role can take it: SQL reaches advisory locks, relation locks
 * and the locks of the objects that DDL names, never a lock of this class, and
 * the function that takes it for another node answers only superusers and
 * sessions that proved they come from a node of the cluster.  (An advisory
 * lock, as 0.2 used, is in a key space every role shares: any role could hold
 * the key of a table and stop all writers of it, review finding S3-03.)  Not
 * LOCK TABLE either: a mode that conflicts with itself needs the UPDATE,
 * DELETE or TRUNCATE privilege, which a role that may only INSERT does not
 * have.  Readers are never blocked.
 *
 * The wait is bounded: by the session's lock_timeout when it has one, and in
 * any case by kingres_shard.node_timeout, so that a writer that waits behind
 * a prepared transaction of a crashed origin (which keeps its locks until it is
 * resolved) gets a clear error instead of waiting for ever.
 */
void
kingres_shard_lock_reference_table(const char *qualified_name)
{
	RangeVar   *rv = makeRangeVarFromNameList(textToQualifiedNameList(cstring_to_text(qualified_name)));
	Oid			relid = RangeVarGetRelid(rv, NoLock, true);
	LOCKTAG		tag;
	int			nest;
	char		buf[32];
	ErrorContextCallback errcallback;

	if (!OidIsValid(relid))
		ereport(ERROR,
				(errcode(ERRCODE_UNDEFINED_TABLE),
				 errmsg("reference table \"%s\" does not exist on this node", qualified_name)));
	SET_LOCKTAG_OBJECT(tag, MyDatabaseId, KS_REFWRITE_LOCK_CLASS, relid, 0);

	nest = NewGUCNestLevel();
	if (LockTimeout == 0 || LockTimeout > kingres_shard_node_timeout * 1000)
	{
		snprintf(buf, sizeof(buf), "%d", kingres_shard_node_timeout * 1000);
		(void) set_config_option("lock_timeout", buf, PGC_USERSET, PGC_S_SESSION,
								 GUC_ACTION_SAVE, true, 0, false);
	}
	errcallback.callback = lock_wait_error_context;
	errcallback.arg = (void *) qualified_name;
	errcallback.previous = error_context_stack;
	error_context_stack = &errcallback;
	(void) LockAcquire(&tag, ExclusiveLock, false, false);
	error_context_stack = errcallback.previous;
	AtEOXact_GUC(true, nest);
}

/*
 * kingres.internal_lock_reference_table(name text) returns void
 *
 * The same for another node's writer, which sends it in its forwarded session.
 */
PG_FUNCTION_INFO_V1(kingres_internal_lock_reference_table);

Datum
kingres_internal_lock_reference_table(PG_FUNCTION_ARGS)
{
	if (!superuser() && !kingres_shard_session_forwarded())
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied for the internal functions of kingres_shard")));
	kingres_shard_lock_reference_table(text_to_cstring(PG_GETARG_TEXT_PP(0)));
	PG_RETURN_VOID();
}

/*
 * kingres.internal_invalidate_relation(rel regclass) returns void
 *
 * Called when the catalog of the cluster changes: the plans of statements on a
 * table that was planned with the old catalog (a write that did not fan out,
 * because the table was not yet a reference table) must be made again.
 */
PG_FUNCTION_INFO_V1(kingres_internal_invalidate_relation);

Datum
kingres_internal_invalidate_relation(PG_FUNCTION_ARGS)
{
	CacheInvalidateRelcacheByRelid(PG_GETARG_OID(0));
	PG_RETURN_VOID();
}

/*
 * kingres_shard_refwrite_lock_sql
 *
 * The statement that takes the lock of kingres_shard_lock_reference_table on
 * the node it is sent to.
 */
char *
kingres_shard_refwrite_lock_sql(const char *qualified_name)
{
	return psprintf("SELECT " KINGRES_SHARD_SCHEMA ".internal_lock_reference_table(%s)",
					quote_literal_cstr(qualified_name));
}

/*
 * Serialize the writers of the reference tables a statement uses (review
 * finding S2-06): on every target, in the order of the list (node id order),
 * take the lock of each table in name order.  The same order everywhere makes
 * such writers wait for each other without a deadlock, and a writer that gets
 * all its locks runs after the commit of every earlier writer on every node,
 * so the statement sees the same rows on each node.  The locks are held to the
 * end of the distributed transaction.
 */
static void
lock_reference_tables(KsFanoutState *s)
{
	ListCell   *lc;

	foreach(lc, s->targets)
	{
		KsFanTarget *t = (KsFanTarget *) lfirst(lc);
		ListCell   *lc2;

		if (t->is_local)
		{
			foreach(lc2, s->locknames)
				kingres_shard_lock_reference_table((char *) lfirst(lc2));
		}
		else
		{
			KsConn	   *kc = kingres_shard_get_conn(t->host, t->port, false, NULL);

			kingres_shard_begin_write_xact(kc);
			foreach(lc2, s->locknames)
				PQclear(kingres_shard_exec(kc, kingres_shard_refwrite_lock_sql((char *) lfirst(lc2))));
		}
	}
}

static void
run_all(KsFanoutState *s)
{
	EState	   *estate = s->css.ss.ps.state;
	ParamListInfo params = estate->es_param_list_info;
	MemoryContext old;
	ListCell   *lc;
	uint64		first_count = 0;
	bool		have_first = false;
	uint64		local_count = 0;
	bool		have_local = false;
	uint64		total = 0;
	int64		origin_placement = 0;
	bool	   *ran = NULL;		/* the targets the statement ran on */
	KsMergeShares *shares = NULL;
	int			nran = 0;
	int			nkeep = -1;		/* a shipped source: how many parameters of the statement the text uses */

	if (s->mergeinfo != NIL)
		nkeep = intVal(list_nth(s->mergeinfo, FO_MI_FIRST_PARAM)) - 1;

	if (IsInParallelMode())
		ereport(ERROR,
				(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
				 errmsg("a statement for several nodes cannot run in a parallel worker")));

	old = MemoryContextSwitchTo(estate->es_query_cxt);
	s->rows = tuplestore_begin_heap(false, false, work_mem);
	s->rowcxt = AllocSetContextCreate(estate->es_query_cxt,
									  "kingres_shard fanout rows",
									  ALLOCSET_DEFAULT_SIZES);
	MemoryContextSwitchTo(old);

	/*
	 * The groups of this statement are those of the placement it was planned with
	 * (a cached or generic plan can be older than the catalog this node holds
	 * now); a placement that changed since then is a different set of groups, and
	 * nothing has run yet.
	 */
	if (s->all_rows)
	{
		/* the window of the placement check at the start of the run (P2D-02) */
		if (s->kind == FO_KIND_INSERT_SELECT)
			kingres_shard_fault_point("insel_before_start_check");
		kingres_shard_placement_check_plan(s->colocation_id, s->plan_placement);
		origin_placement = s->plan_placement;
	}

	/* A transaction uses one node of a group (design 4.4); nothing has been sent yet. */
	foreach(lc, s->targets)
	{
		KsFanTarget *t = (KsFanTarget *) lfirst(lc);

		if (!t->is_local)
			kingres_shard_group_rule(t->host, t->port);
	}

	if (s->locknames != NIL)
	{
		lock_reference_tables(s);
		check_node_set(s);
	}

	/*
	 * A MERGE whose source is routed (design 7.4): the source is read here, once, and kept by the
	 * group that owns the bucket of each row's key, before the first group runs anything (the
	 * bound of merge_max_source_bytes is met, or not, before any group has changed a row).
	 */
	ran = palloc0(sizeof(bool) * Max(list_length(s->targets), 1));
	if (s->mergeinfo != NIL)
	{
		List	   *gids = NIL;

		/* the window between the check of the placement at the start and the read of the source (review P12M-03) */
		kingres_shard_fault_point(FO_IS_WRITE_JOIN(s->kind) ? "wj_before_collect" : "merge_before_collect");
		foreach(lc, s->targets)
			gids = lappend_int(gids, ((KsFanTarget *) lfirst(lc))->group_id);
		/* an UPDATE ... FROM with no key to route by: the colocation group 0 makes the collector keep one share that every group gets */
		shares = kingres_shard_merge_collect(strVal(list_nth(s->mergeinfo, FO_MI_SOURCE_SQL)), params,
											 intVal(list_nth(s->mergeinfo, FO_MI_NCOLS)),
											 (FO_IS_WRITE_JOIN(s->kind) && list_length(s->mergeinfo) > FO_MI_BROADCAST &&
											  intVal(list_nth(s->mergeinfo, FO_MI_BROADCAST)) != 0) ? 0 : s->colocation_id,
											 gids, estate->es_query_cxt, FO_IS_WRITE_JOIN(s->kind));
	}

	foreach(lc, s->targets)
	{
		KsFanTarget *t = (KsFanTarget *) lfirst(lc);
		uint64		count;
		int			nextra = 0;
		const char **extra = NULL;
		int			tidx = foreach_current_index(lc);

		if (shares != NULL)
		{
			int			c;

			nextra = intVal(list_nth(s->mergeinfo, FO_MI_NCOLS));
			/* a group with no row of the source acts on nothing, unless an action reaches target rows that have no source row */
			if (intVal(list_nth(s->mergeinfo, FO_MI_NO_SKIP)) == 0 &&
				kingres_shard_merge_share_rows(shares, t->group_id) == 0)
				continue;
			extra = palloc(sizeof(char *) * Max(nextra, 1));
			for (c = 0; c < nextra; c++)
				extra[c] = kingres_shard_merge_share_array(shares, t->group_id, c);
		}
		ran[tidx] = true;

		/* a point per group: kill:n or wait stops the statement between two groups */
		if (s->kind == FO_KIND_INSERT_SELECT)
			kingres_shard_fault_point("insel_before_group");
		if (FO_FIRES_MERGE_POINTS(s->kind))
			kingres_shard_fault_point(nran == 0 ? "merge_before_first_group" : "merge_between_groups");
		if (FO_IS_WRITE_JOIN(s->kind))
			kingres_shard_fault_point(nran == 0 ? "wj_before_first_group" : "wj_between_groups");
		nran++;

		if (t->is_local)
		{
			count = run_local(s, params, true, nextra, extra, nkeep);
			local_count = count;
			have_local = true;
		}
		else
		{
			KsConn	   *kc = kingres_shard_get_conn(t->host, t->port, false, NULL);
			const char **values;
			Oid		   *types;
			int			nparams;
			PGresult   *res;

			if (s->colocation_id != 0)
				kingres_shard_ser_note_conn(kc);
			kingres_shard_begin_write_xact(kc);
			values = kingres_shard_params_to_text(params, &types, &nparams);
			if (nkeep >= 0 && nparams > nkeep)
				nparams = nkeep;	/* P12M-01: the arrays follow the last parameter the text uses */
			if (nextra > 0)
			{
				const char **values2 = palloc(sizeof(char *) * (nparams + nextra));
				Oid		   *types2 = palloc(sizeof(Oid) * (nparams + nextra));
				int			c;

				if (nparams > 0)
				{
					memcpy(values2, values, sizeof(char *) * nparams);
					memcpy(types2, types, sizeof(Oid) * nparams);
				}
				for (c = 0; c < nextra; c++)
				{
					values2[nparams + c] = extra[c];
					types2[nparams + c] = TEXTARRAYOID;
				}
				values = values2;
				types = types2;
				nparams += nextra;
			}
			if (FO_IS_DIST_WRITE(s->kind))
			{
				/* the error of a group is turned into what it means (KS001 on a change of primary, 4.6) */
				res = kingres_shard_exec_params(kc, s->sql, nparams, types, values, false);
				if (res == NULL || (PQresultStatus(res) != PGRES_COMMAND_OK &&
									PQresultStatus(res) != PGRES_TUPLES_OK))
					kingres_shard_fragment_error(kc, res, FO_IS_MERGE(s->kind) ? "MERGE" :
												 FO_IS_WRITE_JOIN(s->kind) ? "UPDATE ... FROM or DELETE ... USING" : "colocated INSERT ... SELECT");
			}
			else
				res = kingres_shard_exec_params(kc, s->sql, nparams, types, values, true);
			count = strtoull(PQcmdTuples(res), NULL, 10);
			if (s->all_rows && s->returns_rows)
				store_remote_rows(s, res);
			else
				PQclear(res);
		}

		if (!have_first)
		{
			first_count = count;
			have_first = true;
		}
		else if (!s->all_rows && count != first_count)
			ereport(ERROR,
					(errcode(ERRCODE_DATA_CORRUPTED),
					 errmsg("the copies of a reference table differ"),
					 errdetail("The statement affected %llu rows on one node and %llu on another.",
							   (unsigned long long) first_count,
							   (unsigned long long) count),
					 errhint("Compare the table on the nodes; kingres.create_reference_table() copies it again only on a new node.")));
		total += count;
		if (s->kind == FO_KIND_INSERT_SELECT)
			kingres_shard_fault_point("insel_after_group");
	}
	(void) have_local;
	kingres_shard_fault_point("fanout_after_run");
	if (s->kind == FO_KIND_INSERT_SELECT)
		kingres_shard_fault_point("insel_before_recheck");
	/* the groups have all run; the transaction commits (two-phase when several groups wrote) after this */
	if (FO_FIRES_MERGE_POINTS(s->kind))
		kingres_shard_fault_point("merge_before_commit");
	if (FO_IS_WRITE_JOIN(s->kind))
		kingres_shard_fault_point("wj_before_commit");

	/*
	 * The map version rule (design/shard-phase4.md): a write to a distributed
	 * table is run on the groups one after the other; a bucket that moved
	 * between two of those statements would be missed.  Every group is still
	 * locked by this transaction (the statement holds ROW EXCLUSIVE on the parent
	 * of the table there, which the switch of a move cannot get past), so its
	 * partitions cannot have changed since the statement ran on it; when every
	 * group (and this node) has the placement the groups were chosen with, no
	 * bucket moved while the statement ran.
	 */
	if (s->all_rows)
	{
		foreach(lc, s->targets)
		{
			KsFanTarget *t = (KsFanTarget *) lfirst(lc);
			int64		theirs;

			/* a group that the statement skipped (a routed source with no row for it) changed nothing */
			if (!ran[foreach_current_index(lc)])
				continue;
			if (t->is_local)
				theirs = kingres_shard_placement_hash_now(s->colocation_id);
			else
			{
				KsConn	   *kc = kingres_shard_get_conn(t->host, t->port, false, NULL);
				theirs = kingres_shard_probe_placement(kc, s->colocation_id);
			}
			if (theirs != origin_placement)
				ereport(ERROR,
						(errcode(ERRCODE_KINGRES_STALE_MAP),
						 errmsg("the bucket map changed while the statement was running (node %s:%d has another placement of the buckets)",
								t->host, t->port),
						 errhint("A bucket moved between shard groups; nothing was changed.  Repeat the statement.")));
		}
	}

	/* A reference table's result is the local one; a distributed one's is the sum. */
	s->processed = s->all_rows ? total : (have_local ? local_count : first_count);
}

static TupleTableSlot *
fo_exec_scan(CustomScanState *node)
{
	KsFanoutState *s = (KsFanoutState *) node;
	TupleTableSlot *slot = node->ss.ss_ScanTupleSlot;

	if (!s->done)
	{
		run_all(s);
		s->done = true;
	}

	if (!s->returns_rows)
	{
		if (!s->counted)
		{
			node->ss.ps.state->es_processed += s->processed;
			s->counted = true;
		}
		return NULL;
	}

	ExecClearTuple(slot);
	if (!tuplestore_gettupleslot(s->rows, true, false, slot))
		return NULL;
	node->ss.ps.state->es_processed++;
	return slot;
}

static void
fo_end_scan(CustomScanState *node)
{
	KsFanoutState *s = (KsFanoutState *) node;

	if (s->rows != NULL)
		tuplestore_end(s->rows);
	s->rows = NULL;
	if (s->rowcxt != NULL)
		MemoryContextDelete(s->rowcxt);
	s->rowcxt = NULL;
}

/* A write is never run twice. */
static void
fo_rescan(CustomScanState *node)
{
}

/* The text of a statement on one line (white space runs become one blank), for EXPLAIN. */
static char *
flatten_sql(const char *sql)
{
	StringInfoData flat;
	const char *p;
	bool		pending_space = false;

	initStringInfo(&flat);
	for (p = sql; *p; p++)
	{
		if (*p == '\n' || *p == '\r' || *p == '\t' || *p == ' ')
		{
			pending_space = (flat.len > 0);
			continue;
		}
		if (pending_space)
			appendStringInfoChar(&flat, ' ');
		pending_space = false;
		appendStringInfoChar(&flat, *p);
	}
	return flat.data;
}

static void
fo_explain_scan(CustomScanState *node, List *ancestors, ExplainState *es)
{
	KsFanoutState *s = (KsFanoutState *) node;

	if (s->kind == FO_KIND_INSERT_SELECT)
		ExplainPropertyText("Pushed", "colocated INSERT ... SELECT (every group reads and writes its own buckets)", es);
	else if (s->kind == FO_KIND_MERGE)
		ExplainPropertyText("Pushed", "colocated MERGE (every group owning a bucket of the target runs it over its own buckets)", es);
	else if (s->kind == FO_KIND_MERGE_ROUTED)
	{
		ExplainPropertyText("Pushed", "MERGE with a routed source (this node reads the source and sends each row to the group of its key)", es);
		ExplainPropertyText("Source SQL", flatten_sql(strVal(list_nth(s->mergeinfo, FO_MI_SOURCE_SQL))), es);
	}
	else if (s->kind == FO_KIND_WRITE_JOIN)
		ExplainPropertyText("Pushed", "colocated UPDATE ... FROM / DELETE ... USING (every group owning a bucket of the target runs it over its own buckets)", es);
	else if (s->kind == FO_KIND_WRITE_JOIN_ROUTED)
	{
		bool		bc = list_length(s->mergeinfo) > FO_MI_BROADCAST && intVal(list_nth(s->mergeinfo, FO_MI_BROADCAST)) != 0;

		ExplainPropertyText("Pushed", bc ?
							"UPDATE ... FROM / DELETE ... USING with a read side sent whole to every group (this node reads the other tables once)" :
							"UPDATE ... FROM / DELETE ... USING with a read side routed by the distribution key (this node reads the other tables and sends each row to the group of its key)", es);
		ExplainPropertyText("Source SQL", flatten_sql(strVal(list_nth(s->mergeinfo, FO_MI_SOURCE_SQL))), es);
	}
	ExplainPropertyInteger("Nodes", NULL, list_length(s->targets), es);
	ExplainPropertyText("Result", s->all_rows ? "sum over the nodes" : "reference table: copies must agree", es);
	ExplainPropertyText("Remote SQL", flatten_sql(s->sql), es);
}
