/*-------------------------------------------------------------------------
 *
 * atomic_vis.c
 *	  Atomic visibility of distributed transactions (phase 8, design
 *	  phase8-atomic-visibility.md), increment P8-1 part 1: the settings, the
 *	  clock and the boot id, and the two instance settings that kingresd
 *	  changes on every node (seams document phase8-av-seams.md, 2.5 and 2.6).
 *
 * What is built here, and what is not.  The SQL objects the control plane
 * looks for (the script of the new version) exist, and so do the settings
 * with their bounds and defaults.  The recording of member rows in the
 * prepare batch, the report and the reader (P8-1 part 2, P8-2) are not
 * built: the setting atomic_visibility accepts only "off", and
 * kingres.av_set_mode() refuses any other mode, so that no node claims to
 * record what it does not write.  Nothing here changes the behaviour of a
 * statement or of a commit.
 *
 * The clock.  kingres_shard.mono_us() reads CLOCK_BOOTTIME (it keeps counting
 * while the machine is suspended, which is the point: a pause must make rows
 * look old, not young).  Values of two nodes are never compared, and a value is
 * compared with another only within one boot_id, a random number taken when the
 * postmaster loads the library.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/atomic_vis.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include <time.h>

#include "fmgr.h"
#include "access/xact.h"
#include "lib/stringinfo.h"
#include "miscadmin.h"
#include "nodes/makefuncs.h"
#include "nodes/parsenodes.h"
#include "nodes/value.h"
#include "portability/instr_time.h"
#include "utils/builtins.h"
#include "utils/fmgroids.h"
#include "utils/guc.h"

#include "atomic_vis.h"

PG_FUNCTION_INFO_V1(kingres_mono_us);
PG_FUNCTION_INFO_V1(kingres_av_boot_id);
PG_FUNCTION_INFO_V1(kingres_av_uptime_us);
PG_FUNCTION_INFO_V1(kingres_av_set_window_action);
PG_FUNCTION_INFO_V1(kingres_av_set_kill);

int			kingres_shard_av_mode = KS_AV_OFF;
int			kingres_shard_av_scope = KS_AV_SCOPE_AUTOCOMMIT;
bool		kingres_shard_av_kill = false;
int			kingres_shard_dtx_window = 1000;
int			kingres_shard_av_slop = 500;
int			kingres_shard_av_wait_timeout = 5000;
int			kingres_shard_av_max_rounds = 20;
int			kingres_shard_av_young_wait = 6000;
int			kingres_shard_dtx_window_action = KS_AV_ACTION_COUNT;
int			kingres_shard_dtx_member_retention = 60000;
int			kingres_shard_dtx_member_max_rows = 5000000;
int			kingres_shard_av_max_parts = 16;

/* taken once, in the postmaster, and inherited by every backend */
static int64 av_boot_id = 0;
static int64 av_start_us = 0;

static const struct config_enum_entry av_mode_options[] = {
	{"off", KS_AV_OFF, false},
	{"record", KS_AV_RECORD, false},
	{"observe", KS_AV_OBSERVE, false},
	{"enforce", KS_AV_ENFORCE, false},
	{NULL, 0, false}
};

static const struct config_enum_entry av_scope_options[] = {
	{"autocommit", KS_AV_SCOPE_AUTOCOMMIT, false},
	{"statements", KS_AV_SCOPE_STATEMENTS, false},
	{NULL, 0, false}
};

static const struct config_enum_entry av_action_options[] = {
	{"count", KS_AV_ACTION_COUNT, false},
	{"rollback", KS_AV_ACTION_ROLLBACK, false},
	{NULL, 0, false}
};

int64
kingres_shard_mono_us(void)
{
#if defined(CLOCK_BOOTTIME) && !defined(WIN32)
	struct timespec ts;

	if (clock_gettime(CLOCK_BOOTTIME, &ts) == 0)
		return (int64) ts.tv_sec * 1000000 + ts.tv_nsec / 1000;
#endif
	{
		instr_time	now;

		INSTR_TIME_SET_CURRENT(now);
		return (int64) INSTR_TIME_GET_MICROSEC(now);
	}
}

/*
 * The mode is locked at "off" until the recording is built (see the top of
 * the file): a database that says "record" must write the member rows.  The
 * check hook is the one place to remove when P8-1 part 2 lands.
 */
static bool
check_av_mode(int *newval, void **extra, GucSource source)
{
	if (*newval != KS_AV_OFF)
	{
		GUC_check_errcode(ERRCODE_FEATURE_NOT_SUPPORTED);
		GUC_check_errmsg("atomic visibility cannot be switched on in this version of kingres_shard");
		GUC_check_errdetail("The recording of the participants of a distributed transaction is not built yet (phase 8, increment P8-1), so the only mode is \"off\".");
		return false;
	}
	return true;
}

void
kingres_shard_av_init(void)
{
	uint64		id = 0;

	if (!pg_strong_random(&id, sizeof(id)))
		id = (uint64) kingres_shard_mono_us() * UINT64CONST(0x9E3779B97F4A7C15) ^ (uint64) MyProcPid;
	id &= UINT64CONST(0x7FFFFFFFFFFFFFFF);
	if (id == 0)
		id = 1;
	av_boot_id = (int64) id;
	av_start_us = kingres_shard_mono_us();

	DefineCustomEnumVariable("kingres_shard.atomic_visibility",
							 "Atomic visibility of distributed transactions in this database.",
							 "off, record, observe or enforce; set only by kingres.av_set_mode().",
							 &kingres_shard_av_mode,
							 KS_AV_OFF,
							 av_mode_options,
							 PGC_SUSET, 0,
							 check_av_mode, NULL, NULL);
	DefineCustomEnumVariable("kingres_shard.atomic_visibility_scope",
							 "The statements that atomic visibility covers.",
							 "autocommit: a statement outside a transaction block; statements: every statement of a transaction block in READ COMMITTED.",
							 &kingres_shard_av_scope,
							 KS_AV_SCOPE_AUTOCOMMIT,
							 av_scope_options,
							 PGC_SUSET, 0,
							 NULL, NULL, NULL);
	DefineCustomBoolVariable("kingres_shard.atomic_visibility_kill",
							 "The kill switch of atomic visibility on this instance.",
							 "Statements that start after it is set run as without the mode; recording and readiness are not touched.",
							 &kingres_shard_av_kill,
							 false,
							 PGC_SIGHUP, 0,
							 NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.dtx_window",
							"The longest prepare phase of a distributed transaction that atomic visibility accepts.",
							NULL,
							&kingres_shard_dtx_window,
							1000, 100, 30000,
							PGC_SIGHUP, GUC_UNIT_MS,
							NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.av_slop",
							"The allowance for the difference between the clocks of two nodes in the report of atomic visibility.",
							NULL,
							&kingres_shard_av_slop,
							500, 10, 5000,
							PGC_SIGHUP, GUC_UNIT_MS,
							NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.av_wait_timeout",
							"How long a statement waits for a decided distributed transaction to become visible everywhere.",
							NULL,
							&kingres_shard_av_wait_timeout,
							5000, 10, 600000,
							PGC_USERSET, GUC_UNIT_MS,
							NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.av_max_rounds",
							"The most rounds of validation of one statement.",
							NULL,
							&kingres_shard_av_max_rounds,
							20, 1, 1000,
							PGC_USERSET, 0,
							NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.av_young_wait",
							"How long a statement waits for a node that has just started, been promoted or had a clock jump.",
							NULL,
							&kingres_shard_av_young_wait,
							6000, 100, 600000,
							PGC_USERSET, GUC_UNIT_MS,
							NULL, NULL, NULL);
	DefineCustomEnumVariable("kingres_shard.dtx_window_action",
							 "What the origin does when the prepare phase of a distributed transaction is longer than dtx_window.",
							 "count: only the counter; rollback: roll the transaction back before the decision is written.",
							 &kingres_shard_dtx_window_action,
							 KS_AV_ACTION_COUNT,
							 av_action_options,
							 PGC_SIGHUP, 0,
							 NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.dtx_member_retention",
							"How long a member row of a distributed transaction is kept.",
							"Never less than twice the window of the report (2 * (dtx_window + av_slop)); kingresd refuses a value below it.",
							&kingres_shard_dtx_member_retention,
							60000, 200, 86400000,
							PGC_SIGHUP, GUC_UNIT_MS,
							NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.dtx_member_max_rows",
							"The most member rows of distributed transactions kept on this node.",
							NULL,
							&kingres_shard_dtx_member_max_rows,
							5000000, 1000, 1000000000,
							PGC_SIGHUP, 0,
							NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.av_max_parts",
							"The most participant groups of a recorded distributed transaction (they are written into the 200 character gid).",
							NULL,
							&kingres_shard_av_max_parts,
							16, 2, 16,
							PGC_SIGHUP, 0,
							NULL, NULL, NULL);
}

/* kingres.mono_us(): CLOCK_BOOTTIME of this machine in microseconds. */
Datum
kingres_mono_us(PG_FUNCTION_ARGS)
{
	PG_RETURN_INT64(kingres_shard_mono_us());
}

/* kingres.av_boot_id(): the random number of this instance start. */
Datum
kingres_av_boot_id(PG_FUNCTION_ARGS)
{
	PG_RETURN_INT64(av_boot_id);
}

/* kingres.av_uptime_us(): how long ago the library was loaded by the postmaster. */
Datum
kingres_av_uptime_us(PG_FUNCTION_ARGS)
{
	PG_RETURN_INT64(kingres_shard_mono_us() - av_start_us);
}

/*
 * ALTER SYSTEM SET name = 'value' and a reload: an instance setting that does
 * not travel with the write-ahead log, so kingresd sets it on every node.  The
 * names are fixed by the two callers, never a user's text.
 */
static void
av_alter_system(const char *name, const char *value)
{
	AlterSystemStmt *stmt;
	VariableSetStmt *set;
	A_Const    *arg;

	/*
	 * ALTER SYSTEM cannot be rolled back and PostgreSQL refuses it inside a transaction block; a function cannot tell whether its caller is the top level
	 * statement, so the block itself is what is refused (the call of kingresd is one statement in autocommit).  A caller that made the change and then
	 * rolled back would otherwise leave an instance setting changed that its transaction says it did not change.
	 */
	if (IsTransactionBlock())
		ereport(ERROR,
				(errcode(ERRCODE_ACTIVE_SQL_TRANSACTION),
				 errmsg("%s cannot run inside a transaction block", name)));
	stmt = makeNode(AlterSystemStmt);
	set = makeNode(VariableSetStmt);
	arg = makeNode(A_Const);

	arg->val.sval.type = T_String;
	arg->val.sval.sval = pstrdup(value);
	arg->isnull = false;
	arg->location = -1;
	set->kind = VAR_SET_VALUE;
	set->name = pstrdup(name);
	set->args = list_make1(arg);
	set->is_local = false;
	stmt->setstmt = set;

	AlterSystemSetConfigFile(stmt);
	(void) OidFunctionCall0(F_PG_RELOAD_CONF);
}

/* kingres.av_set_window_action(action text) */
Datum
kingres_av_set_window_action(PG_FUNCTION_ARGS)
{
	text	   *t;
	char	   *action;

	if (PG_ARGISNULL(0))
		ereport(ERROR,
				(errcode(ERRCODE_INVALID_PARAMETER_VALUE),
				 errmsg("the window action must not be null")));
	t = PG_GETARG_TEXT_PP(0);
	action = text_to_cstring(t);
	if (strcmp(action, "count") != 0 && strcmp(action, "rollback") != 0)
		ereport(ERROR,
				(errcode(ERRCODE_INVALID_PARAMETER_VALUE),
				 errmsg("the window action must be count or rollback")));
	av_alter_system("kingres_shard.dtx_window_action", action);
	PG_RETURN_VOID();
}

/* kingres.av_set_kill(on boolean) */
Datum
kingres_av_set_kill(PG_FUNCTION_ARGS)
{
	if (PG_ARGISNULL(0))
		ereport(ERROR,
				(errcode(ERRCODE_INVALID_PARAMETER_VALUE),
				 errmsg("the kill switch must be true or false")));
	av_alter_system("kingres_shard.atomic_visibility_kill", PG_GETARG_BOOL(0) ? "on" : "off");
	PG_RETURN_VOID();
}
