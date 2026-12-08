/*-------------------------------------------------------------------------
 *
 * av_spike.c
 *	  Spike of phase 8 (P8-S): swap the statement snapshot in a chained
 *	  ExecutorStart_hook for a candidate snapshot that is registered.
 *
 * What the spike shows (see README.md and the test script):
 *	- the swap of queryDesc->snapshot (registered, not only pushed) works
 *	  on PostgreSQL 18 and 19 with cassert, with parallel query, EXPLAIN,
 *	  EXPLAIN ANALYZE, and leaves no snapshot leak;
 *	- cursors are refused by the extension (DECLARE is seen in the utility hook);
 *	- a report function run by SPI read-only under a pushed candidate sees the
 *	  candidate's content.
 *
 * The hook acts only on top-level statements: nesting level 0, counted with
 * ExecutorRun_hook, so a query run by SPI from a function is never swapped.
 *
 * Copyright (c) 2026, RooyeKhat Media Co
 * SPDX-License-Identifier: AGPL-3.0-only
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/xact.h"
#include "executor/executor.h"
#include "executor/spi.h"
#include "fmgr.h"
#include "nodes/parsenodes.h"
#include "tcop/utility.h"
#include "utils/builtins.h"
#include "utils/guc.h"
#include "utils/resowner.h"
#include "utils/snapmgr.h"
#include "utils/xid8.h"

#include "pg_compat.h"

AV_MODULE_MAGIC();

PG_FUNCTION_INFO_V1(av_capture);
PG_FUNCTION_INFO_V1(av_release);
PG_FUNCTION_INFO_V1(av_swaps);
PG_FUNCTION_INFO_V1(av_local_query);
PG_FUNCTION_INFO_V1(av_latest_lookup);

static ExecutorStart_hook_type prev_ExecutorStart = NULL;
static ExecutorRun_hook_type prev_ExecutorRun = NULL;
static ProcessUtility_hook_type prev_ProcessUtility = NULL;

static Snapshot candidate = NULL;	/* registered with TopTransactionResourceOwner */
static bool swap_enabled = true;
static bool in_declare = false;
static int	run_depth = 0;
static int64 swaps = 0;
static int64 refused_cursor = 0;
static int64 mismatches = 0;

static void
av_drop_candidate(bool unregister)
{
	if (candidate != NULL)
	{
		if (unregister)
			UnregisterSnapshotFromOwner(candidate, TopTransactionResourceOwner);
		candidate = NULL;
	}
}

static void
av_xact_callback(XactEvent event, void *arg)
{
	switch (event)
	{
		case XACT_EVENT_PRE_COMMIT:
		case XACT_EVENT_PARALLEL_PRE_COMMIT:
			/* the owner would warn about a leak at commit: give it back first */
			av_drop_candidate(true);
			break;
		case XACT_EVENT_ABORT:
		case XACT_EVENT_PARALLEL_ABORT:
			/* the resource owner releases it without a warning on abort */
			av_drop_candidate(false);
			break;
		default:
			break;
	}
}

static void
av_ExecutorStart(QueryDesc *queryDesc, int eflags)
{
	if (swap_enabled && candidate != NULL && run_depth == 0 && !in_declare &&
		queryDesc->operation == CMD_SELECT)
	{
		Snapshot	old = queryDesc->snapshot;

		/*
		 * CreateQueryDesc registered queryDesc->snapshot and FreeQueryDesc
		 * unregisters it: take our own reference first, then give the old one
		 * back.  The candidate itself stays registered with the transaction.
		 *
		 * standard_ExecutorStart and standard_ExecutorRun assert that the ACTIVE
		 * snapshot is queryDesc->snapshot (execMain.c), so the top of the
		 * active stack is replaced too (pop the old entry, push the candidate:
		 * the stack stays balanced for the caller's own PopActiveSnapshot).
		 * The candidate is registered, so PushActiveSnapshot uses it as it is
		 * and es_snapshot and the active snapshot are one pointer (the assert
		 * of execParallel.c).
		 */
		if (GetActiveSnapshot() == old)
		{
			queryDesc->snapshot = RegisterSnapshot(candidate);
			PopActiveSnapshot();
			UnregisterSnapshot(old);
			PushActiveSnapshot(queryDesc->snapshot);
			swaps++;
		}
		else
			mismatches++;
	}
	else if (candidate != NULL && in_declare)
		refused_cursor++;

	if (prev_ExecutorStart)
		prev_ExecutorStart(queryDesc, eflags);
	else
		standard_ExecutorStart(queryDesc, eflags);
}

static void
av_ExecutorRun(QueryDesc *queryDesc, ScanDirection direction, uint64 count)
{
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
}

static void
av_ProcessUtility(PlannedStmt *pstmt, const char *queryString,
				  bool readOnlyTree, ProcessUtilityContext context,
				  ParamListInfo params, QueryEnvironment *queryEnv,
				  DestReceiver *dest, QueryCompletion *qc)
{
	bool		was = in_declare;

	if (IsA(pstmt->utilityStmt, DeclareCursorStmt))
		in_declare = true;
	PG_TRY();
	{
		if (prev_ProcessUtility)
			prev_ProcessUtility(pstmt, queryString, readOnlyTree, context,
								params, queryEnv, dest, qc);
		else
			standard_ProcessUtility(pstmt, queryString, readOnlyTree, context,
									params, queryEnv, dest, qc);
	}
	PG_FINALLY();
	{
		in_declare = was;
	}
	PG_END_TRY();
}

void
_PG_init(void)
{
	DefineCustomBoolVariable("av_spike.swap",
							 "Swap the statement snapshot for the captured candidate.",
							 NULL, &swap_enabled, true, PGC_USERSET, 0,
							 NULL, NULL, NULL);
	prev_ExecutorStart = ExecutorStart_hook;
	ExecutorStart_hook = av_ExecutorStart;
	prev_ExecutorRun = ExecutorRun_hook;
	ExecutorRun_hook = av_ExecutorRun;
	prev_ProcessUtility = ProcessUtility_hook;
	ProcessUtility_hook = av_ProcessUtility;
	RegisterXactCallback(av_xact_callback, NULL);
}

Datum
av_capture(PG_FUNCTION_ARGS)
{
	Snapshot	snap;

	if (candidate != NULL)
		av_drop_candidate(true);
	snap = GetLatestSnapshot();
	candidate = RegisterSnapshotOnOwner(snap, TopTransactionResourceOwner);
	PG_RETURN_TEXT_P(cstring_to_text(psprintf("xmin=%u xmax=%u xcnt=%u",
											  candidate->xmin, candidate->xmax,
											  candidate->xcnt)));
}

Datum
av_release(PG_FUNCTION_ARGS)
{
	av_drop_candidate(true);
	PG_RETURN_VOID();
}

Datum
av_swaps(PG_FUNCTION_ARGS)
{
	PG_RETURN_INT64(swaps);
}

/* run one read-only query through SPI under the pushed candidate */
Datum
av_local_query(PG_FUNCTION_ARGS)
{
	char	   *sql = text_to_cstring(PG_GETARG_TEXT_PP(0));
	char	   *res = NULL;
	MemoryContext callercxt = CurrentMemoryContext;

	if (candidate == NULL)
		ereport(ERROR, (errmsg("no candidate snapshot captured")));
	PushActiveSnapshot(candidate);
	SPI_connect();
	if (SPI_execute(sql, true, 1) != SPI_OK_SELECT || SPI_processed != 1)
		ereport(ERROR, (errmsg("av_local_query: not a one-row select")));
	res = SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1);
	if (res != NULL)
		res = MemoryContextStrdup(callercxt, res);
	SPI_finish();
	PopActiveSnapshot();
	if (res == NULL)
		PG_RETURN_NULL();
	PG_RETURN_TEXT_P(cstring_to_text(res));
}

/* the dtx_id of the member row of an xid8, read with the latest snapshot */
Datum
av_latest_lookup(PG_FUNCTION_ARGS)
{
	FullTransactionId x = DatumGetFullTransactionId(PG_GETARG_DATUM(0));
	char	   *sql = psprintf("SELECT dtx_id FROM av_member WHERE xid = '%llu'::xid8",
							   (unsigned long long) U64FromFullTransactionId(x));
	char	   *res = NULL;
	MemoryContext callercxt = CurrentMemoryContext;

	PushActiveSnapshot(GetLatestSnapshot());
	SPI_connect();
	if (SPI_execute(sql, true, 1) != SPI_OK_SELECT)
		ereport(ERROR, (errmsg("av_latest_lookup failed")));
	if (SPI_processed == 1)
	{
		res = SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1);
		if (res != NULL)
			res = MemoryContextStrdup(callercxt, res);
	}
	SPI_finish();
	PopActiveSnapshot();
	if (res == NULL)
		PG_RETURN_NULL();
	PG_RETURN_TEXT_P(cstring_to_text(res));
}
