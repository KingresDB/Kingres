/*-------------------------------------------------------------------------
 *
 * atomic_read.c
 *	  Atomic visibility of distributed transactions (phase 8, increments P8-2 and P8-3): the reader of a covered statement (design 3.4, 4.3 to 4.8).
 *
 * What a statement is covered (3.4): a top-level SELECT of a transaction that has not written, in READ COMMITTED, that reads the groups of two or more
 * shard groups through the distributed scans, with no cursor, no function of the user that can read a table and no repartitioned join.  The hooks:
 *
 *	  ExecutorStart   classifies the statement; in "observe" it runs the protocol as a SHADOW (one round, counted, never waiting, never failing) and the
 *	                  statement then runs as today on the sessions of the transaction; in "enforce" it runs ROUNDS until one validates, swaps the snapshot of
 *					  the local group for the validated candidate and lets the statement read the other groups through the helper sessions of the round.
 *	  ExecutorRun and ProcessUtility
 *	                  count the nesting: only a top-level statement is covered (not one that a function runs).
 *	  ExecutorEnd     ends the helper transactions of the statement.
 *
 * A round (4.3): one acquisition at ALL groups in parallel: on the helper session of each remote group "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
 * SELECT * FROM kingres.av_report(Wt)" (the first statement takes the snapshot that the helper then keeps), and at the local group a candidate snapshot with
 * the report run under it by SPI.  The span of the acquisition, from the first send to the last answer, is bounded by av_slop; a round whose span is longer
 * is not trusted.  The reports are checked (4.3 step 2: ready, young, settings, ...) and validated (atomic_report.c, step 3).  A violation, or a span too
 * long, ends every helper transaction and the candidate, waits (1, 2, 4, ... ms) and starts a NEW round at all groups (retake all, C1): the proof (4.6) is
 * about the snapshots of one round.  Bounds: av_wait_timeout for the statement, av_max_rounds, av_young_wait for a node that is young.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/atomic_read.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/parallel.h"
#include "access/xact.h"
#include "catalog/pg_proc.h"
#include "catalog/pg_type.h"
#include "commands/explain.h"
#include "commands/explain_format.h"
#include "executor/executor.h"
#include "nodes/extensible.h"
#include "executor/spi.h"
#include "miscadmin.h"
#include "nodes/nodeFuncs.h"
#include "nodes/plannodes.h"
#include "storage/latch.h"
#include "tcop/utility.h"
#include "utils/builtins.h"
#include "utils/lsyscache.h"
#include "utils/memutils.h"
#include "utils/snapmgr.h"
#include "utils/wait_classes.h"

#include "atomic_read.h"
#include "atomic_report.h"
#include "atomic_vis.h"
#include "catalog.h"
#include "dist_scan.h"
#include "fragment_scan.h"
#include "kingres_shard.h"
#include "node_conn.h"

static ExecutorStart_hook_type prev_ExecutorStart = NULL;
static ExecutorRun_hook_type prev_ExecutorRun = NULL;
static ExecutorEnd_hook_type prev_ExecutorEnd = NULL;
static ProcessUtility_hook_type prev_ProcessUtility = NULL;

static int	reader_depth = 0;	/* inside the protocol: the statements of the report and the lookup (SPI) are not statements of the user */
static int	run_depth = 0;		/* nested ExecutorRun */
static int	util_depth = 0;		/* nested utility statements (EXPLAIN and EXECUTE do not count) */
static int	explain_depth = 0;	/* inside EXPLAIN: a verdict is wanted for a plan that has a scan of this extension, in every mode */
static bool in_declare = false;

/* what the statement that is being started has learned (also for EXPLAIN) */
typedef struct AvStmt
{
	bool		have_verdict;
	char		verdict[192];
	bool		explained;
	int			rounds;
	int64		waited_us;
	int			violations;
	bool		active;			/* the statement reads through validated helper sessions */
	QueryDesc  *qd;				/* the statement of the validated helpers: only its ExecutorEnd ends them */
} AvStmt;

static AvStmt av_stmt;

/* what the plan of a statement tells (design 3.4) */
typedef struct AvInfo
{
	bool		has_scan;
	bool		remote_statement;
	bool		repartition;
	bool		user_function;
	bool		unknown_scan;
	Bitmapset  *groups;
	ParamListInfo params;
} AvInfo;

typedef struct AvTarget
{
	int			group;
	bool		local;
	char	   *host;
	int			port;
	KsConn	   *kc;
} AvTarget;

bool
kingres_shard_av_ctx_active(void)
{
	return av_stmt.active;
}

/* ------------------------------------------------------------------------
 * The plan: which groups, and what makes a statement not covered
 * ---------------------------------------------------------------------- */

static bool
av_func_walker(Node *node, AvInfo *info)
{
	if (node == NULL)
		return false;
	if (IsA(node, FuncExpr))
	{
		Oid			fid = ((FuncExpr *) node)->funcid;

		if (fid >= FirstNormalObjectId && func_volatile(fid) != PROVOLATILE_IMMUTABLE)
			info->user_function = true;
	}
	else if (IsA(node, OpExpr))
	{
		Oid			fid = ((OpExpr *) node)->opfuncid;

		if (OidIsValid(fid) && fid >= FirstNormalObjectId && func_volatile(fid) != PROVOLATILE_IMMUTABLE)
			info->user_function = true;
	}
	return expression_tree_walker(node, av_func_walker, info);
}

static void av_scan_plan(Plan *plan, AvInfo *info);

static void
av_scan_plans(List *plans, AvInfo *info)
{
	ListCell   *lc;

	foreach(lc, plans)
		av_scan_plan((Plan *) lfirst(lc), info);
}

static void
av_scan_plan(Plan *plan, AvInfo *info)
{
	if (plan == NULL)
		return;
	check_stack_depth();
	(void) av_func_walker((Node *) plan->targetlist, info);
	(void) av_func_walker((Node *) plan->qual, info);
	switch (nodeTag(plan))
	{
		case T_CustomScan:
			{
				CustomScan *cs = (CustomScan *) plan;
				const char *name = cs->methods != NULL ? cs->methods->CustomName : NULL;

				(void) av_func_walker((Node *) cs->custom_exprs, info);
				if (name != NULL && strcmp(name, "Kingres Distributed Scan") == 0)
				{
					info->has_scan = true;
					if (!kingres_shard_distscan_groups(cs, info->params, &info->groups))
						info->unknown_scan = true;
				}
				else if (name != NULL && strcmp(name, "Kingres Fragment Scan") == 0)
				{
					bool		repart = false;

					info->has_scan = true;
					if (!kingres_shard_fragscan_groups(cs, info->params, &info->groups, &repart))
						info->unknown_scan = true;
					if (repart)
						info->repartition = true;
				}
				else if (name != NULL && strncmp(name, "Kingres", 7) == 0)
				{
					/* a remote statement or a fan-out: one group, or a write */
					info->has_scan = true;
					info->remote_statement = true;
				}
				av_scan_plans(cs->custom_plans, info);
			}
			break;
		case T_Append:
			av_scan_plans(((Append *) plan)->appendplans, info);
			break;
		case T_MergeAppend:
			av_scan_plans(((MergeAppend *) plan)->mergeplans, info);
			break;
		case T_BitmapAnd:
			av_scan_plans(((BitmapAnd *) plan)->bitmapplans, info);
			break;
		case T_BitmapOr:
			av_scan_plans(((BitmapOr *) plan)->bitmapplans, info);
			break;
		case T_NestLoop:
		case T_MergeJoin:
		case T_HashJoin:
			(void) av_func_walker((Node *) ((Join *) plan)->joinqual, info);
			break;
		case T_FunctionScan:
			(void) av_func_walker((Node *) ((FunctionScan *) plan)->functions, info);
			break;
		case T_Limit:
			(void) av_func_walker(((Limit *) plan)->limitOffset, info);
			(void) av_func_walker(((Limit *) plan)->limitCount, info);
			break;
		case T_Result:
			(void) av_func_walker(((Result *) plan)->resconstantqual, info);
			break;
		default:
			break;
	}
	av_scan_plan(plan->lefttree, info);
	av_scan_plan(plan->righttree, info);
}

static void
av_scan_statement(PlannedStmt *pstmt, ParamListInfo params, AvInfo *info)
{
	MemoryContext tmp = AllocSetContextCreate(CurrentMemoryContext, "kingres_shard atomic visibility plan walk", ALLOCSET_SMALL_SIZES);
	MemoryContext old = MemoryContextSwitchTo(tmp);
	Bitmapset  *groups = NULL;
	int			g = -1;

	memset(info, 0, sizeof(AvInfo));
	info->params = params;
	av_scan_plan(pstmt->planTree, info);
	av_scan_plans(pstmt->subplans, info);
	groups = info->groups;
	MemoryContextSwitchTo(old);
	/* the bitmap is made in tmp: copy it out */
	info->groups = bms_copy(groups);
	(void) g;
	MemoryContextDelete(tmp);
}

/* ------------------------------------------------------------------------
 * The verdict (3.4) and EXPLAIN (4.8)
 * ---------------------------------------------------------------------- */

static const char *
av_mode_name(void)
{
	switch (kingres_shard_av_mode)
	{
		case KS_AV_RECORD:
			return "record";
		case KS_AV_OBSERVE:
			return "observe";
		case KS_AV_ENFORCE:
			return "enforce";
		default:
			return "off";
	}
}

/* NULL when the statement is covered, else the reason (the labels of seams document 2.2 and of EXPLAIN) and the counter that counts it */
static const char *
av_not_covered_reason(const AvInfo *info, KsAvCounter *counter)
{
	*counter = KS_AVC_NC_SINGLE;
	if (kingres_shard_av_kill)
	{
		*counter = KS_AVC_NC_KILL;
		return "kill switch";
	}
	if (IsolationUsesXactSnapshot())
	{
		*counter = KS_AVC_NC_ISOLATION;
		return "isolation level";
	}
	if (TransactionIdIsValid(GetTopTransactionIdIfAny()) || kingres_shard_conn_any_wrote())
	{
		*counter = KS_AVC_NC_WRITTEN;
		return "transaction has written";
	}
	if (kingres_shard_av_scope == KS_AV_SCOPE_AUTOCOMMIT && IsTransactionBlock())
	{
		*counter = KS_AVC_NC_WRITTEN;
		return "transaction block (scope autocommit)";
	}
	if (in_declare)
	{
		*counter = KS_AVC_NC_CURSOR;
		return "cursor";
	}
	if (info->user_function)
	{
		*counter = KS_AVC_NC_FUNCTION;
		return "user function";
	}
	if (info->repartition)
	{
		*counter = KS_AVC_NC_REPART;
		return "repartitioned join";
	}
	if (info->unknown_scan || info->remote_statement || bms_num_members(info->groups) < 2)
	{
		*counter = KS_AVC_NC_SINGLE;
		return "single group";
	}
	return NULL;
}

void
kingres_shard_av_explain(ExplainState *es)
{
	if (!av_stmt.have_verdict || av_stmt.explained)
		return;
	av_stmt.explained = true;
	if (es->analyze && av_stmt.rounds > 0)
	{
		char	   *full = psprintf("%s, rounds %d, waited %.1f ms, violations seen %d", av_stmt.verdict, av_stmt.rounds,
									(double) av_stmt.waited_us / 1000.0, av_stmt.violations);

		ExplainPropertyText("Atomic visibility", full, es);
	}
	else
		ExplainPropertyText("Atomic visibility", av_stmt.verdict, es);
}

/* A top-level statement of a transaction that has not written is a candidate for coverage: the planner will not plan a repartitioned join (N3). */
bool
kingres_shard_av_planning_avoids_repartition(void)
{
	kingres_shard_av_refresh_mode();
	if (kingres_shard_av_mode != KS_AV_ENFORCE || !kingres_shard_av_avoid_repartition || kingres_shard_av_kill)
		return false;
	if (run_depth > 0 || util_depth > 0 || in_declare || IsolationUsesXactSnapshot() || IsParallelWorker())
		return false;
	if (TransactionIdIsValid(GetTopTransactionIdIfAny()))
		return false;
	if (kingres_shard_av_scope == KS_AV_SCOPE_AUTOCOMMIT && IsTransactionBlock())
		return false;
	return true;
}

/* ------------------------------------------------------------------------
 * A round
 * ---------------------------------------------------------------------- */

static void
av_sleep_ms(long ms)
{
	(void) WaitLatch(MyLatch, WL_LATCH_SET | WL_TIMEOUT | WL_EXIT_ON_PM_DEATH, ms, PG_WAIT_EXTENSION);
	ResetLatch(MyLatch);
	CHECK_FOR_INTERRUPTS();
}

/* the primary of a group (the node a read goes to) */
static void
av_target_for(const KsCatalog *cat, int group, AvTarget *t)
{
	ListCell   *lc;

	memset(t, 0, sizeof(AvTarget));
	t->group = group;
	if (group == cat->local_group_id)
	{
		t->local = true;
		return;
	}
	foreach(lc, cat->nodes)
	{
		KsNode	   *n = (KsNode *) lfirst(lc);

		if (n->group_id == group && n->is_primary && n->is_active)
		{
			t->host = pstrdup(n->host);
			t->port = n->port;
			return;
		}
	}
	ereport(ERROR,
			(errcode(ERRCODE_KINGRES_AV_UNAVAILABLE),
			 errmsg("shard group %d has no active primary to read", group),
			 errhint("Repeat the statement when the group has a primary.")));
}

static void
av_fail(int sqlstate, KsAvCounter counter, const char *what, const char *detail)
{
	kingres_shard_av_bump(KS_AVC_VALID_FAILED, 1);
	kingres_shard_av_bump(counter, 1);
	ereport(ERROR,
			(errcode(sqlstate),
			 errmsg("atomic visibility: %s", what),
			 detail != NULL ? errdetail("%s", detail) : 0,
			 errhint("The statement read nothing; repeat it.  EXPLAIN shows how it is covered, and kingres_shard.atomic_visibility_kill switches the mode off.")));
}

/* the report of the local group, under the candidate snapshot, by SPI (design 4.2) */
static AvReport *
av_local_report(Snapshot snap, int64 wt_us)
{
	Oid			types[1] = {INT8OID};
	Datum		args[1];
	const char *vals[AV_REPORT_NCOLS];
	MemoryContext outer = CurrentMemoryContext;
	AvReport   *r = palloc(sizeof(AvReport));
	int			i;

	args[0] = Int64GetDatum(wt_us);
	PushActiveSnapshot(snap);
	kingres_shard_av_reader_scope(true);
	PG_TRY();
	{
		if (SPI_connect() != SPI_OK_CONNECT)
			elog(ERROR, "SPI_connect failed");
		if (SPI_execute_with_args("SELECT * FROM kingres.av_report($1)", 1, types, args, NULL, true, 1) != SPI_OK_SELECT ||
			SPI_processed != 1 || SPI_tuptable->tupdesc->natts != AV_REPORT_NCOLS)
			elog(ERROR, "kingres.av_report did not answer one row of %d columns", AV_REPORT_NCOLS);
		for (i = 0; i < AV_REPORT_NCOLS; i++)
		{
			char	   *s = SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, i + 1);

			vals[i] = (s == NULL) ? NULL : MemoryContextStrdup(outer, s);
		}
		SPI_finish();
	}
	PG_FINALLY();
	{
		kingres_shard_av_reader_scope(false);
		PopActiveSnapshot();
	}
	PG_END_TRY();
	kingres_shard_av_parse_report(vals, r);
	return r;
}

static int
av_remote_error_state(PGresult *res)
{
	int			st = kingres_shard_result_sqlstate(res);

	if (st == ERRCODE_UNDEFINED_FUNCTION || st == ERRCODE_UNDEFINED_TABLE || st == ERRCODE_INVALID_SCHEMA_NAME || st == ERRCODE_INSUFFICIENT_PRIVILEGE)
		return ERRCODE_KINGRES_AV_EVIDENCE_MISSING;
	return st;
}

/* one remote answer: the report row, or an error that says which node */
static AvReport *
av_remote_report(AvTarget *t, PGresult *res)
{
	const char *vals[AV_REPORT_NCOLS];
	AvReport   *r = palloc(sizeof(AvReport));
	int			i;

	if (res == NULL)
		ereport(ERROR,
				(errcode(ERRCODE_CONNECTION_FAILURE),
				 errmsg("the helper session of atomic visibility to node %s:%d broke", t->host, t->port)));
	if (PQresultStatus(res) != PGRES_TUPLES_OK || PQntuples(res) != 1 || PQnfields(res) != AV_REPORT_NCOLS)
	{
		int			st = (PQresultStatus(res) == PGRES_FATAL_ERROR) ? av_remote_error_state(res) : ERRCODE_KINGRES_AV_EVIDENCE_MISSING;
		char	   *msg = (PQresultErrorField(res, PG_DIAG_MESSAGE_PRIMARY) != NULL) ? pstrdup(PQresultErrorField(res, PG_DIAG_MESSAGE_PRIMARY)) : "no report";

		PQclear(res);
		kingres_shard_av_bump(KS_AVC_VALID_FAILED, 1);
		kingres_shard_av_bump(st == ERRCODE_KINGRES_AV_EVIDENCE_MISSING ? KS_AVC_ERR_EVIDENCE : KS_AVC_ERR_UNAVAILABLE, 1);
		ereport(ERROR,
				(errcode(st),
				 errmsg("atomic visibility: node %s:%d (group %d) did not give its report: %s", t->host, t->port, t->group, msg),
				 errhint("Every primary needs kingres_shard with the objects of atomic visibility (ALTER EXTENSION kingres_shard UPDATE).")));
	}
	for (i = 0; i < AV_REPORT_NCOLS; i++)
		vals[i] = PQgetisnull(res, 0, i) ? NULL : pstrdup(PQgetvalue(res, 0, i));
	PQclear(res);
	kingres_shard_av_parse_report(vals, r);
	return r;
}

/*
 * One acquisition at every group, in parallel (design 4.3 step 1).  reps (one for each target) get the reports; *local_snap the candidate snapshot of the
 * local group (registered; NULL when the local group is not in the statement); *span_us the time from the first send to the last answer.
 */
static void
av_acquire(AvTarget *t, int nt, AvReport **reps, Snapshot *local_snap, int64 *span_us)
{
	int64		wt = kingres_shard_av_wt_us();
	char	   *rsql = psprintf("SELECT * FROM kingres.av_report(" INT64_FORMAT ")", wt);
	int64		t0;
	int			i;

	*local_snap = NULL;
	for (i = 0; i < nt; i++)
		if (!t[i].local)
			t[i].kc = kingres_shard_get_conn_role(t[i].host, t[i].port, false, NULL, KS_CONN_HELPER);
	t0 = kingres_shard_mono_us();
	for (i = 0; i < nt; i++)
		if (!t[i].local)
			kingres_shard_helper_send_begin(t[i].kc, rsql);
	/* a point of the tests: the local snapshot is taken after this, the others were taken at the sends */
	kingres_shard_fault_point("av_acquire_gap");
	for (i = 0; i < nt; i++)
		if (t[i].local)
		{
			/* the candidate: taken now, while the other groups take theirs; its report is computed while they answer */
			*local_snap = RegisterSnapshot(GetLatestSnapshot());
			reps[i] = av_local_report(*local_snap, wt);
		}
	for (i = 0; i < nt; i++)
		if (!t[i].local)
			reps[i] = av_remote_report(&t[i], kingres_shard_helper_collect(t[i].kc));
	*span_us = kingres_shard_mono_us() - t0;
}

/* is id an element of the text array "{a,b}" (the ids contain no comma, quote or brace) */
static bool
av_array_has(const char *arr, const char *id)
{
	size_t		n = strlen(id);
	const char *p = arr;

	while (*p != '\0')
	{
		const char *start;

		while (*p == '{' || *p == ',' || *p == '"')
			p++;
		start = p;
		while (*p != '\0' && *p != ',' && *p != '}' && *p != '"')
			p++;
		if ((size_t) (p - start) == n && strncmp(start, id, n) == 0)
			return true;
		while (*p == '}' || *p == '"')
			p++;
	}
	return false;
}

/* the unresolved lookups of step 3: one more question to the group, in the snapshot it holds; found ids make violations (id, pending_at) */
static void
av_lookups(AvTarget *t, int nt, Snapshot local_snap, List *unresolved, List **violations)
{
	int			i;
	ListCell   *lc;
	char	  **asked = palloc0(sizeof(char *) * nt);

	for (i = 0; i < nt; i++)
	{
		StringInfoData arr;
		bool		any = false;

		initStringInfo(&arr);
		appendStringInfoChar(&arr, '{');
		foreach(lc, unresolved)
		{
			AvUnresolved *u = (AvUnresolved *) lfirst(lc);

			if (u->group != t[i].group)
				continue;
			appendStringInfo(&arr, "%s\"%s\"", any ? "," : "", u->id);
			any = true;
		}
		appendStringInfoChar(&arr, '}');
		if (!any)
			continue;
		asked[i] = psprintf("SELECT kingres.av_lookup(%s::pg_catalog.text[])", quote_literal_cstr(arr.data));
		if (!t[i].local)
			kingres_shard_helper_send(t[i].kc, asked[i]);
	}
	for (i = 0; i < nt; i++)
	{
		char	   *found = NULL;

		if (asked[i] == NULL)
			continue;
		if (t[i].local)
		{
			MemoryContext outer = CurrentMemoryContext;

			PushActiveSnapshot(local_snap);
			kingres_shard_av_reader_scope(true);
			PG_TRY();
			{
				if (SPI_connect() != SPI_OK_CONNECT)
					elog(ERROR, "SPI_connect failed");
				if (SPI_execute(asked[i], true, 1) != SPI_OK_SELECT || SPI_processed != 1)
					elog(ERROR, "kingres.av_lookup did not answer");
				found = MemoryContextStrdup(outer, SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1));
				SPI_finish();
			}
			PG_FINALLY();
			{
				kingres_shard_av_reader_scope(false);
				PopActiveSnapshot();
			}
			PG_END_TRY();
		}
		else
		{
			PGresult   *res = kingres_shard_helper_collect(t[i].kc);

			if (res == NULL || PQresultStatus(res) != PGRES_TUPLES_OK || PQntuples(res) != 1)
			{
				PQclear(res);
				av_fail(ERRCODE_KINGRES_AV_EVIDENCE_MISSING, KS_AVC_ERR_EVIDENCE, "a lookup of the evidence failed", NULL);
			}
			found = pstrdup(PQgetvalue(res, 0, 0));
			PQclear(res);
		}
		/* the found ids are the transactions visible at this group */
		foreach(lc, unresolved)
		{
			AvUnresolved *u = (AvUnresolved *) lfirst(lc);

			if (u->group == t[i].group && av_array_has(found, u->id))
			{
				AvViolation *v = palloc(sizeof(AvViolation));

				v->id = u->id;
				v->group = u->pending_at;
				*violations = lappend(*violations, v);
			}
		}
	}
}

static void
av_release_round(Snapshot *local_snap)
{
	if (*local_snap != NULL)
	{
		UnregisterSnapshot(*local_snap);
		*local_snap = NULL;
	}
	kingres_shard_helper_end_all();
}

/*
 * The protocol for one statement.  enforce: rounds until one validates (true, with *local_snap the candidate of the local group and the helper sessions
 * holding their snapshots) or an error (the bounds, the evidence).  observe (the shadow): one round, counted, never waiting, never failing: false.
 */
static bool
av_protocol(AvInfo *info, bool enforce, Snapshot *local_snap)
{
	const KsCatalog *cat = kingres_shard_catalog();
	int			nt = bms_num_members(info->groups);
	AvTarget   *t = palloc0(sizeof(AvTarget) * nt);
	AvReport  **reps = palloc0(sizeof(AvReport *) * nt);
	int64	   *boots = palloc0(sizeof(int64) * nt);
	int64		stmt_start = kingres_shard_mono_us();
	int64		young_since = 0;
	int			rounds = 0;
	int			g = -1;
	int			i = 0;
	long		backoff_ms = 1;
	int64		wt = kingres_shard_av_wt_us();
	int			total_violations = 0;
	bool		retaken = false;

	while ((g = bms_next_member(info->groups, g)) >= 0)
		av_target_for(cat, g, &t[i++]);

	/* the coordinator must bound its own writers too: in enforce the window is enforced whatever the setting says, but a node that says count is not what the cluster expects (C1) */
	if (enforce && kingres_shard_dtx_window_action != KS_AV_ACTION_ROLLBACK)
		av_fail(ERRCODE_KINGRES_AV_EVIDENCE_MISSING, KS_AVC_ERR_EVIDENCE, "kingres_shard.dtx_window_action of this node is not rollback", NULL);

	for (;;)
	{
		int64		span;
		int64		elapsed_ms;
		int			bad_group;
		bool		only_young;
		const char *why;
		List	   *violations = NIL;
		List	   *unresolved = NIL;
		int			found;

		*local_snap = NULL;
		rounds++;
		av_stmt.rounds = rounds;
		elapsed_ms = (kingres_shard_mono_us() - stmt_start) / 1000;
		if (enforce && (rounds > kingres_shard_av_max_rounds || elapsed_ms > kingres_shard_av_wait_timeout))
		{
			char	   *detail = psprintf("%d rounds in %d ms; the bounds are kingres_shard.av_max_rounds = %d and kingres_shard.av_wait_timeout = %d ms",
										  rounds - 1, (int) elapsed_ms, kingres_shard_av_max_rounds, kingres_shard_av_wait_timeout);

			kingres_shard_av_bump(KS_AVC_ROUNDS_SUM, rounds - 1);
			kingres_shard_av_bump(KS_AVC_ROUNDS_COUNT, 1);
			av_fail(ERRCODE_KINGRES_AV_UNAVAILABLE, KS_AVC_ERR_UNAVAILABLE,
					"a distributed transaction that is decided is not yet visible at every group it touched, or the groups were too far apart in time", detail);
		}
		av_acquire(t, nt, reps, local_snap, &span);

		/* the evidence (step 2) */
		/*
		 * The settings of the coordinator itself: it is a node of the cluster too, and the reports only speak for the groups of the statement (M4).  The report of
		 * each group carries the hash the cluster expects; this node's own must be that one.
		 */
		for (i = 0; i < nt; i++)
		{
			char		mine[33];

			kingres_shard_av_settings_hash(true, mine);
			if (reps[i]->expected_hash[0] != '\0' && strcmp(mine, reps[i]->expected_hash) != 0)
			{
				av_release_round(local_snap);
				if (!enforce)
					return false;
				av_fail(ERRCODE_KINGRES_AV_EVIDENCE_MISSING, KS_AVC_ERR_EVIDENCE,
						"the settings of this node (the coordinator of the statement) are not the ones the cluster expects",
						psprintf("This node's settings hash is %s and the expected one is %s.", mine, reps[i]->expected_hash));
			}
		}
		for (i = 0; i < nt; i++)
		{
			if (boots[i] != 0 && boots[i] != reps[i]->boot_id)
			{
				av_release_round(local_snap);
				if (enforce)
					av_fail(ERRCODE_KINGRES_AV_UNAVAILABLE, KS_AVC_ERR_UNAVAILABLE, "a node restarted while the statement was starting", NULL);
				return false;
			}
			boots[i] = reps[i]->boot_id;
		}
		why = kingres_shard_av_evidence(reps, nt, kingres_shard_av_slop, &bad_group, &only_young);
		if (why != NULL)
		{
			av_release_round(local_snap);
			if (!enforce)
				return false;		/* the shadow counts nothing when the evidence is not there */
			if (only_young)
			{
				if (young_since == 0)
					young_since = kingres_shard_mono_us();
				if ((kingres_shard_mono_us() - young_since) / 1000 > kingres_shard_av_young_wait)
					av_fail(ERRCODE_KINGRES_AV_UNAVAILABLE, KS_AVC_ERR_UNAVAILABLE,
							psprintf("shard group %d is still young after %d ms", bad_group, kingres_shard_av_young_wait),
							"A node that has just started, been promoted or had a clock jump cannot give evidence for Wt + dtx_window; kingres_shard.av_young_wait is the bound.");
				av_sleep_ms(100);
				stmt_start += 100 * 1000;	/* the wait for a young node has a budget of its own (design 4.3 step 2, N6) */
				av_stmt.waited_us += 100 * 1000;
				rounds--;				/* a wait for a young node is not a round (M1) */
				continue;
			}
			av_fail(ERRCODE_KINGRES_AV_EVIDENCE_MISSING, KS_AVC_ERR_EVIDENCE,
					psprintf("shard group %d cannot give the evidence this statement needs: %s", bad_group, why),
					"Atomic visibility fails a statement it cannot prove consistent rather than read a possibly fractured state.");
		}

		/* the span (step 1): a round whose acquisition took longer than the slop is not trusted */
		if (span > (int64) kingres_shard_av_slop * 1000)
		{
			av_release_round(local_snap);
			if (!enforce)
				return false;
			retaken = true;
			av_sleep_ms(backoff_ms);
			av_stmt.waited_us += backoff_ms * 1000;
			backoff_ms = Min(backoff_ms * 2, 100);
			continue;
		}

		/* the rules (step 3) */
		found = kingres_shard_av_validate(reps, nt, wt, &violations, &unresolved);
		(void) found;
		if (unresolved != NIL)
			av_lookups(t, nt, *local_snap, unresolved, &violations);
		if (violations == NIL)
		{
			av_stmt.violations = total_violations;
			if (!enforce)
			{
				/* the shadow: its snapshots are not used */
				av_release_round(local_snap);
				kingres_shard_av_bump(KS_AVC_ROUNDS_SUM, rounds);
				kingres_shard_av_bump(KS_AVC_ROUNDS_COUNT, 1);
				return false;
			}
			kingres_shard_av_bump(KS_AVC_ROUNDS_SUM, rounds);
			kingres_shard_av_bump(KS_AVC_ROUNDS_COUNT, 1);
			kingres_shard_av_bump(KS_AVC_WAIT_US, (uint64) av_stmt.waited_us);
			kingres_shard_av_bump(KS_AVC_WAIT_COUNT, 1);
			kingres_shard_av_bump(retaken ? KS_AVC_VALID_RETAKEN : KS_AVC_VALID_OK, 1);
			return true;
		}
		total_violations += list_length(violations);
		av_stmt.violations = total_violations;
		if (!enforce)
		{
			av_release_round(local_snap);
			kingres_shard_av_bump(KS_AVC_SHADOW_VIOLATIONS, list_length(violations));
			kingres_shard_av_bump(KS_AVC_ROUNDS_SUM, rounds);
			kingres_shard_av_bump(KS_AVC_ROUNDS_COUNT, 1);
			return false;
		}
		/* resolve (step 4): retake EVERYTHING after a wait; a snapshot of this round is never kept across it (C1) */
		av_release_round(local_snap);
		retaken = true;
		av_sleep_ms(backoff_ms);
		av_stmt.waited_us += backoff_ms * 1000;
		backoff_ms = Min(backoff_ms * 2, 100);
	}
}

/* ------------------------------------------------------------------------
 * The hooks
 * ---------------------------------------------------------------------- */

static void
av_start_plain(QueryDesc *queryDesc, int eflags)
{
	if (prev_ExecutorStart)
		prev_ExecutorStart(queryDesc, eflags);
	else
		standard_ExecutorStart(queryDesc, eflags);
}

static void
av_ExecutorStart(QueryDesc *queryDesc, int eflags)
{
	AvInfo		info;
	KsAvCounter counter;
	const char *reason;
	bool		explain_only = (eflags & EXEC_FLAG_EXPLAIN_ONLY) != 0;
	const char *mode;
	Snapshot	local_snap = NULL;
	bool		validated = false;
	bool		enforce;

	kingres_shard_av_refresh_mode();
	mode = av_mode_name();
	if (reader_depth > 0)
	{
		/* a statement of the protocol itself (the report, the lookup): not the user's, and the state of the user's statement is not touched */
		av_start_plain(queryDesc, eflags);
		return;
	}
	av_stmt.have_verdict = false;
	av_stmt.explained = false;
	av_stmt.rounds = 0;
	av_stmt.waited_us = 0;
	av_stmt.violations = 0;
	if (av_stmt.active)
	{
		/* a statement that failed in the middle left its helpers: end them before anything is acquired */
		av_stmt.active = false;
		av_stmt.qd = NULL;
	}
	if (IsParallelWorker() || queryDesc->operation != CMD_SELECT || run_depth > 0 || (util_depth > 0 && !in_declare) ||
		(kingres_shard_av_mode < KS_AV_OBSERVE && explain_depth == 0))
	{
		av_start_plain(queryDesc, eflags);
		return;
	}
	/* a statement that is not a SELECT of this extension's scans needs nothing, and is not counted */
	av_scan_statement(queryDesc->plannedstmt, queryDesc->params, &info);
	if (!info.has_scan)
	{
		av_start_plain(queryDesc, eflags);
		return;
	}
	if (kingres_shard_av_mode < KS_AV_OBSERVE)
	{
		/*
		 * EXPLAIN in the mode record says so; in the mode off (the default) it says nothing, so that the plans of an installation that does not use the
		 * mode read as they always did (design 4.8 lists "off"; recorded as a decision in the questions of the design, section 20).
		 */
		if (kingres_shard_av_mode != KS_AV_OFF)
		{
			snprintf(av_stmt.verdict, sizeof(av_stmt.verdict), "%s", mode);
			av_stmt.have_verdict = true;
		}
		av_start_plain(queryDesc, eflags);
		return;
	}
	reason = av_not_covered_reason(&info, &counter);
	if (reason != NULL)
	{
		snprintf(av_stmt.verdict, sizeof(av_stmt.verdict), "%s, not covered: %s", mode, reason);
		av_stmt.have_verdict = true;
		if (!explain_only)
		{
			kingres_shard_av_bump(counter, 1);
			if (kingres_shard_av_strict && counter != KS_AVC_NC_SINGLE && counter != KS_AVC_NC_KILL)
			{
				kingres_shard_av_bump(KS_AVC_ERR_NOT_COVERED, 1);
				ereport(ERROR,
						(errcode(ERRCODE_KINGRES_AV_NOT_COVERED),
						 errmsg("this statement is not covered by atomic visibility: %s", reason),
						 errhint("kingres_shard.atomic_visibility_strict is on.")));
			}
		}
		av_start_plain(queryDesc, eflags);
		return;
	}
	snprintf(av_stmt.verdict, sizeof(av_stmt.verdict), "%s, covered (groups: %d)", mode, bms_num_members(info.groups));
	av_stmt.have_verdict = true;
	if (explain_only)
	{
		av_start_plain(queryDesc, eflags);
		return;
	}
	enforce = (kingres_shard_av_mode == KS_AV_ENFORCE);
	reader_depth++;
	PG_TRY();
	{
		validated = av_protocol(&info, enforce, &local_snap);
	}
	PG_FINALLY();
	{
		reader_depth--;
	}
	PG_END_TRY();
	if (validated)
	{
		if (local_snap != NULL)
		{
			/*
			 * The statement reads the local group in the validated snapshot (design 4.4, F-S1): the query descriptor registered its own snapshot and
			 * the executor asserts that the active snapshot is the descriptor's, so the entry of the active stack is replaced too: register the candidate,
			 * pop the caller's entry, give the old snapshot back, push the candidate.
			 */
			Snapshot	old = queryDesc->snapshot;

			if (GetActiveSnapshot() != old)
			{
				av_release_round(&local_snap);
				kingres_shard_av_bump(KS_AVC_ERR_EVIDENCE, 1);
				ereport(ERROR,
						(errcode(ERRCODE_KINGRES_AV_EVIDENCE_MISSING),
						 errmsg("atomic visibility could not install the validated snapshot of this node"),
						 errhint("This is a bug of atomic visibility: set kingres_shard.atomic_visibility_kill and report it.")));
			}
			queryDesc->snapshot = RegisterSnapshot(local_snap);
			PopActiveSnapshot();
			UnregisterSnapshot(old);
			PushActiveSnapshot(queryDesc->snapshot);
			UnregisterSnapshot(local_snap);
		}
		av_stmt.active = true;
		av_stmt.qd = queryDesc;
	}
	av_start_plain(queryDesc, eflags);
}

static void
av_ExecutorRun(QueryDesc *queryDesc, ScanDirection direction, uint64 count)
{
	ResourceOwner owner = CurrentResourceOwner;

	run_depth++;
	PG_TRY();
	{
		if (prev_ExecutorRun)
			prev_ExecutorRun(queryDesc, direction, count);
		else
			standard_ExecutorRun(queryDesc, direction, count);
	}
	PG_FINALLY();
	{
		run_depth--;
	}
	PG_END_TRY();

	/*
	 * Issue 103.  PostgreSQL 18 logical decoding (ReorderBufferImmediateInvalidation,
	 * reached from pg_create_logical_replication_slot while another transaction
	 * commits) leaves CurrentResourceOwner at TopTransactionResourceOwner after its
	 * "replay" subtransaction.  ExecutorEnd of the calling statement then fails with
	 * "snapshot reference ... is not owned by resource owner TopTransaction".  PG19 restores
	 * the owner itself.  A statement that returns normally leaves the owner it found.
	 */
	CurrentResourceOwner = owner;
}

static void
av_ExecutorEnd(QueryDesc *queryDesc)
{
	if (prev_ExecutorEnd)
		prev_ExecutorEnd(queryDesc);
	else
		standard_ExecutorEnd(queryDesc);
	if (av_stmt.active && av_stmt.qd == queryDesc)
	{
		/* the helper transactions of the statement end with it (design 4.4); the connections stay for the next statement */
		av_stmt.active = false;
		av_stmt.qd = NULL;
		kingres_shard_helper_end_all();
	}
}

static void
av_ProcessUtility(PlannedStmt *pstmt, const char *queryString, bool readOnlyTree, ProcessUtilityContext context, ParamListInfo params,
				  QueryEnvironment *queryEnv, DestReceiver *dest, QueryCompletion *qc)
{
	Node	   *u = pstmt->utilityStmt;
	bool		exempt = IsA(u, ExplainStmt) || IsA(u, ExecuteStmt);
	bool		was_declare = in_declare;
	bool		is_explain = IsA(u, ExplainStmt);

	if (IsA(u, DeclareCursorStmt))
		in_declare = true;
	if (!exempt)
		util_depth++;
	if (is_explain)
		explain_depth++;
	kingres_shard_av_note_utility(u);
	PG_TRY();
	{
		if (prev_ProcessUtility)
			prev_ProcessUtility(pstmt, queryString, readOnlyTree, context, params, queryEnv, dest, qc);
		else
			standard_ProcessUtility(pstmt, queryString, readOnlyTree, context, params, queryEnv, dest, qc);
	}
	PG_FINALLY();
	{
		if (!exempt)
			util_depth--;
		if (is_explain)
			explain_depth--;
		in_declare = was_declare;
	}
	PG_END_TRY();
}

/* a transaction or a subtransaction that ends leaves no validated sessions in force (their remote transactions end with the local one) */
static void
av_xact_callback(XactEvent event, void *arg)
{
	switch (event)
	{
		case XACT_EVENT_COMMIT:
		case XACT_EVENT_PARALLEL_COMMIT:
		case XACT_EVENT_PREPARE:
		case XACT_EVENT_ABORT:
		case XACT_EVENT_PARALLEL_ABORT:
			av_stmt.active = false;
			av_stmt.qd = NULL;
			run_depth = 0;
			util_depth = 0;
			explain_depth = 0;
			in_declare = false;
			break;
		default:
			break;
	}
}

static void
av_subxact_callback(SubXactEvent event, SubTransactionId mySubid, SubTransactionId parentSubid, void *arg)
{
	if (event == SUBXACT_EVENT_ABORT_SUB)
	{
		av_stmt.active = false;
		av_stmt.qd = NULL;
		/* the helper transactions of a statement that failed in a subtransaction end here too (L5): nothing may throw, the call never does */
		kingres_shard_helper_end_all();
	}
}

void
kingres_shard_av_read_init(void)
{
	prev_ExecutorStart = ExecutorStart_hook;
	ExecutorStart_hook = av_ExecutorStart;
	prev_ExecutorRun = ExecutorRun_hook;
	ExecutorRun_hook = av_ExecutorRun;
	prev_ExecutorEnd = ExecutorEnd_hook;
	ExecutorEnd_hook = av_ExecutorEnd;
	prev_ProcessUtility = ProcessUtility_hook;
	ProcessUtility_hook = av_ProcessUtility;
	RegisterXactCallback(av_xact_callback, NULL);
	RegisterSubXactCallback(av_subxact_callback, NULL);
}
