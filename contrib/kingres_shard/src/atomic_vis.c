/*-------------------------------------------------------------------------
 *
 * atomic_vis.c
 *	  Atomic visibility of distributed transactions (phase 8, design
 *	  phase8-atomic-visibility.md): the settings, the clock and the boot id,
 *	  the counters and the clock state in shared memory, the watcher process,
 *	  the writer side of the evidence (the member rows of a distributed
 *	  transaction, the participants in the gid, the bound of the prepare
 *	  phase) and the two instance settings that kingresd changes on every node
 *	  (seams document phase8-av-seams.md, 2.5 and 2.6).  The reader is in
 *	  atomic_read.c and atomic_report.c.
 *
 * The clock.  kingres_shard.mono_us() reads CLOCK_BOOTTIME (it keeps counting
 * while the machine is suspended, which is the point: a pause must make rows
 * look old, not young).  Values of two nodes are never compared, and a value is
 * compared with another only within one boot_id, a random number taken when the
 * postmaster loads the library.  A watcher process compares the boot clock with
 * CLOCK_MONOTONIC every 100 ms: a change of their difference by more than 100 ms
 * is a clock_anomaly that the node recovers from by itself after Wt, and the
 * node is young for Wt + dtx_window after it (and after a promotion).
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

#include "access/genam.h"
#include "access/heapam.h"
#include "access/parallel.h"
#include "access/table.h"
#include "access/twophase.h"
#include "access/xact.h"
#include "access/xlog.h"
#include "catalog/indexing.h"
#include "catalog/pg_db_role_setting.h"
#include "catalog/pg_type.h"
#include "common/cryptohash.h"
#include "common/hashfn.h"
#include "common/sha2.h"
#include "fmgr.h"
#include "lib/stringinfo.h"
#include "libpq/pqsignal.h"
#include "miscadmin.h"
#include "nodes/makefuncs.h"
#include "nodes/parsenodes.h"
#include "nodes/value.h"
#include "portability/instr_time.h"
#include "postmaster/bgworker.h"
#include "postmaster/interrupt.h"
#include "storage/ipc.h"
#include "storage/latch.h"
#include "storage/procarray.h"
#include "storage/shmem.h"
#include "storage/spin.h"
#include "tcop/tcopprot.h"
#include "utils/array.h"
#include "utils/builtins.h"
#include "utils/rel.h"
#include "utils/fmgroids.h"
#include "utils/guc.h"
#include "utils/memutils.h"
#include "utils/snapmgr.h"
#include "utils/wait_classes.h"
#include "utils/xid8.h"

#include "atomic_vis.h"
#include "catalog.h"
#include "forward_auth.h"

PG_FUNCTION_INFO_V1(kingres_mono_us);
PG_FUNCTION_INFO_V1(kingres_av_boot_id);
PG_FUNCTION_INFO_V1(kingres_av_uptime_us);
PG_FUNCTION_INFO_V1(kingres_av_set_window_action);
PG_FUNCTION_INFO_V1(kingres_av_set_kill);
PG_FUNCTION_INFO_V1(kingres_internal_av_record);
PG_FUNCTION_INFO_V1(kingres_internal_av_counter);
PG_FUNCTION_INFO_V1(kingres_internal_av_young);
PG_FUNCTION_INFO_V1(kingres_internal_av_clock_anomaly);
PG_FUNCTION_INFO_V1(kingres_internal_av_last_overrun_age_ms);
PG_FUNCTION_INFO_V1(kingres_internal_av_last_prepare_us);
PG_FUNCTION_INFO_V1(kingres_internal_av_horizon);

PGDLLEXPORT void kingres_shard_av_watch_main(Datum main_arg);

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
int			kingres_shard_av_max_report_rows = 100000;
int			kingres_shard_av_sightings = 0;
bool		kingres_shard_av_strict = false;
bool		kingres_shard_av_avoid_repartition = true;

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

static void av_shmem_request(void);
static void av_shmem_startup(void);
static void av_mode_xact_callback(XactEvent event, void *arg);
static void av_mode_subxact_callback(SubXactEvent event, SubTransactionId mySubid, SubTransactionId parentSubid, void *arg);
static shmem_request_hook_type av_prev_shmem_request_hook = NULL;
static shmem_startup_hook_type av_prev_shmem_startup_hook = NULL;

/*
 * A new instance life: a random boot id and the start time.  Called when the library is loaded and again by the shared memory start-up, which is run again
 * after a crash of a backend (the postmaster restarts without loading the library again): a restart after a crash is a start of the instance (M2).
 */
static void
av_new_boot(void)
{
	uint64		id = 0;

	if (!pg_strong_random(&id, sizeof(id)))
		id = (uint64) kingres_shard_mono_us() * UINT64CONST(0x9E3779B97F4A7C15) ^ (uint64) MyProcPid;
	id &= UINT64CONST(0x7FFFFFFFFFFFFFFF);
	if (id == 0)
		id = 1;
	av_boot_id = (int64) id;
	av_start_us = kingres_shard_mono_us();
}

void
kingres_shard_av_init(void)
{
	av_new_boot();

	/* the counters and the clock state in shared memory, and the watcher of the clocks and of the recovery state */
	av_prev_shmem_request_hook = shmem_request_hook;
	shmem_request_hook = av_shmem_request;
	av_prev_shmem_startup_hook = shmem_startup_hook;
	shmem_startup_hook = av_shmem_startup;
	kingres_shard_av_register_watcher();
	RegisterXactCallback(av_mode_xact_callback, NULL);
	RegisterSubXactCallback(av_mode_subxact_callback, NULL);

	DefineCustomEnumVariable("kingres_shard.atomic_visibility",
							 "Atomic visibility of distributed transactions in this database.",
							 "off, record, observe or enforce; set only by kingres.av_set_mode().",
							 &kingres_shard_av_mode,
							 KS_AV_OFF,
							 av_mode_options,
							 PGC_SUSET, 0,
							 NULL, NULL, NULL);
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
	DefineCustomBoolVariable("kingres_shard.atomic_visibility_strict",
							 "Fail a statement that could not be covered by atomic visibility instead of running it as without the mode.",
							 NULL,
							 &kingres_shard_av_strict,
							 false,
							 PGC_USERSET, 0,
							 NULL, NULL, NULL);
	DefineCustomBoolVariable("kingres_shard.atomic_visibility_avoid_repartition",
							 "Plan a statement that would be covered but for a repartitioned join without the repartition (the complete scan answers).",
							 NULL,
							 &kingres_shard_av_avoid_repartition,
							 true,
							 PGC_USERSET, 0,
							 NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.av_max_report_rows",
							"The most member rows one report of atomic visibility may list.",
							"A group that has more recent rows than this fails the statement as evidence missing instead of sending an unbounded report.",
							&kingres_shard_av_max_report_rows,
							100000, 10, 10000000,
							PGC_SIGHUP, 0,
							NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.av_sightings",
							"The slots of the table in which recovery remembers when it first saw a decision of a distributed transaction.",
							"0: at least 256 and four for each prepared transaction the node allows.  A smaller table makes recovery slower when many decided transactions wait, never wrong.",
							&kingres_shard_av_sightings,
							0, 0, 10000000,
							PGC_POSTMASTER, 0,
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


/* ------------------------------------------------------------------------
 * Shared memory: the counters, the mark of the last member row and the clock state
 * ---------------------------------------------------------------------- */
typedef struct AvShared
{
	pg_atomic_uint64 counters[KS_AVC_NCOUNTERS];
	pg_atomic_uint64 last_prepare_mono;	/* kingres_shard_mono_us() of the last member row written here, 0 none */
	pg_atomic_uint64 last_overrun_mono;	/* the last prepare phase longer than dtx_window counted at this origin, 0 none */
	pg_atomic_uint32 enforce_seen;
	pg_atomic_uint64 mode_epoch;	/* bumped when a transaction that changed an atomic_visibility setting of a database commits on this node */
	slock_t		mutex;
	int64		young_until;	/* kingres_shard_mono_us(): young until then (a promotion or a clock jump), 0 none */
	int64		anomaly_until;	/* clock_anomaly until then, 0 none */
	int64		div_prev;		/* CLOCK_BOOTTIME - CLOCK_MONOTONIC at the last tick */
	bool		have_div;
	bool		seen_recovery;
} AvShared;

static AvShared *av_shared = NULL;

/*
 * The first time (kingres_shard_mono_us) that recovery saw the decision of a gid as committed (M-A).  The table has one slot for each gid that can be waiting: at least
 * 256 and four for each prepared transaction that this node allows (max_prepared_transactions), or kingres_shard.av_sightings when that is set.  Guarded by av_shared->mutex.
 */
typedef struct AvSight
{
	uint64		hash;
	int64		time;			/* 0: the slot is free */
} AvSight;

static AvSight *av_sights = NULL;
static int	av_nsights = 0;

static int
av_sights_wanted(void)
{
	return kingres_shard_av_sightings > 0 ? kingres_shard_av_sightings : Max(256, 4 * max_prepared_xacts);
}


/* the divergence of the two clocks that makes a node report clock_anomaly (design 4.1 "Clock") */
#define AV_CLOCK_JUMP_US 100000

static void
av_shmem_request(void)
{
	if (av_prev_shmem_request_hook)
		av_prev_shmem_request_hook();
	RequestAddinShmemSpace(add_size(MAXALIGN(sizeof(AvShared)), MAXALIGN(mul_size(sizeof(AvSight), av_sights_wanted()))));
}

static void
av_shmem_startup(void)
{
	bool		found;
	int			i;

	if (av_prev_shmem_startup_hook)
		av_prev_shmem_startup_hook();
	av_nsights = av_sights_wanted();
	av_sights = ShmemInitStruct("kingres_shard atomic visibility sightings", mul_size(sizeof(AvSight), av_nsights), &found);
	if (!found)
		memset(av_sights, 0, mul_size(sizeof(AvSight), av_nsights));
	av_shared = ShmemInitStruct("kingres_shard atomic visibility", sizeof(AvShared), &found);
	/* the instance starts here, again after a crash: a new boot id, and everything that was measured before is gone */
	av_new_boot();
	if (!found)
	{
		memset(av_shared, 0, sizeof(AvShared));
		for (i = 0; i < KS_AVC_NCOUNTERS; i++)
			pg_atomic_init_u64(&av_shared->counters[i], 0);
		pg_atomic_init_u64(&av_shared->last_prepare_mono, 0);
		pg_atomic_init_u64(&av_shared->last_overrun_mono, 0);
		pg_atomic_init_u32(&av_shared->enforce_seen, 0);
		pg_atomic_init_u64(&av_shared->mode_epoch, 1);
		SpinLockInit(&av_shared->mutex);
		/* young for Wt + dtx_window from the start, and the last-prepare mark is now: after a crash nothing before it can be told */
		av_shared->young_until = kingres_shard_mono_us() + kingres_shard_av_wt_us() + (int64) kingres_shard_dtx_window * 1000;
		pg_atomic_write_u64(&av_shared->last_prepare_mono, (uint64) kingres_shard_mono_us());
	}
}

/* ------------------------------------------------------------------------
 * The mode of a session that was opened before the stage changed (issue 101)
 *
 * kingres.av_set_mode() writes the mode with ALTER DATABASE ... SET, which a backend reads once, when its session starts.  A pooled or long-lived
 * session would keep the mode of its start for its whole life: it would not record its distributed transactions, and its reads would not be validated,
 * after the database reached enforce.  A backend therefore looks the two settings of its database up again at the start of each transaction (the first
 * call in the transaction) and takes what it finds, when the node says that the settings changed (a shared epoch, bumped when a transaction that
 * changed them commits here) or at the latest every second (a standby, which replays the change and has no statement of it to see).  A transaction that
 * is already running keeps the mode it began with.  A value that the session set itself (SET, a higher source) is left alone, as at the start.
 * ---------------------------------------------------------------------- */
#define AV_MODE_RESCAN_US	1000000

static TimestampTz av_mode_stamp = 0;	/* the start of the transaction that looked last */
static int64 av_mode_scan_us = 0;		/* when the settings were looked up last, 0 never */
static uint64 av_mode_epoch_seen = 0;
static bool av_mode_force = false;		/* the change of the setting was rolled back with its transaction: look again */
static bool av_mode_ddl_pending = false;	/* this transaction changed a setting of atomic visibility */

static uint64
av_mode_epoch(void)
{
	return av_shared ? pg_atomic_read_u64(&av_shared->mode_epoch) : 0;
}

/* The ALTER DATABASE ... SET of one of the settings of atomic visibility is seen by the ProcessUtility hook; the epoch moves when it commits. */
void
kingres_shard_av_note_utility(Node *parsetree)
{
	VariableSetStmt *set;

	if (parsetree == NULL)
		return;
	if (IsA(parsetree, AlterDatabaseSetStmt))
		set = ((AlterDatabaseSetStmt *) parsetree)->setstmt;
	else if (IsA(parsetree, AlterRoleSetStmt))
		set = ((AlterRoleSetStmt *) parsetree)->setstmt;
	else
		return;
	if (set == NULL)
		return;
	if (set->kind == VAR_RESET_ALL ||
		(set->name != NULL && pg_strncasecmp(set->name, "kingres_shard.atomic_visibility", 31) == 0))
		av_mode_ddl_pending = true;
}

static void
av_mode_xact_callback(XactEvent event, void *arg)
{
	switch (event)
	{
		case XACT_EVENT_PREPARE:
			/*
			 * PREPARE TRANSACTION: the change is not visible yet and the transaction does not commit here, so the epoch is not bumped; COMMIT PREPARED runs
			 * in another session and does not move it either.  The one second rescan of a session picks that change up.
			 */
			av_mode_ddl_pending = false;
			av_mode_stamp = 0;
			break;
		case XACT_EVENT_COMMIT:
		case XACT_EVENT_PARALLEL_COMMIT:
			if (av_mode_ddl_pending && av_shared != NULL)
				(void) pg_atomic_fetch_add_u64(&av_shared->mode_epoch, 1);
			av_mode_ddl_pending = false;
			av_mode_stamp = 0;
			break;
		case XACT_EVENT_ABORT:
		case XACT_EVENT_PARALLEL_ABORT:
			/* a value that this transaction took is rolled back with it by the setting machinery */
			av_mode_ddl_pending = false;
			av_mode_stamp = 0;
			av_mode_force = true;
			break;
		default:
			break;
	}
}

static void
av_mode_subxact_callback(SubXactEvent event, SubTransactionId mySubid, SubTransactionId parentSubid, void *arg)
{
	if (event == SUBXACT_EVENT_ABORT_SUB)
	{
		av_mode_stamp = 0;
		av_mode_force = true;
	}
}

/* The stored value of name for this session (the database and role setting that wins), in the current memory context; NULL when none is stored.  *source says which. */
static char *
av_mode_stored(const char *name, GucSource *source)
{
	static const struct
	{
		bool		db;
		bool		role;
		GucSource	source;
	}			order[] = {
		{true, true, PGC_S_DATABASE_USER},
		{false, true, PGC_S_USER},
		{true, false, PGC_S_DATABASE},
		{false, false, PGC_S_GLOBAL},
	};
	Relation	rel;
	int			i;
	char	   *found = NULL;
	size_t		nlen = strlen(name);

	rel = table_open(DbRoleSettingRelationId, AccessShareLock);
	for (i = 0; i < 4 && found == NULL; i++)
	{
		ScanKeyData key[2];
		SysScanDesc scan;
		HeapTuple	tup;

		ScanKeyInit(&key[0], Anum_pg_db_role_setting_setdatabase, BTEqualStrategyNumber, F_OIDEQ,
					ObjectIdGetDatum(order[i].db ? MyDatabaseId : InvalidOid));
		ScanKeyInit(&key[1], Anum_pg_db_role_setting_setrole, BTEqualStrategyNumber, F_OIDEQ,
					ObjectIdGetDatum(order[i].role ? GetSessionUserId() : InvalidOid));
		scan = systable_beginscan(rel, DbRoleSettingDatidRolidIndexId, true, NULL, 2, key);
		tup = systable_getnext(scan);
		if (HeapTupleIsValid(tup))
		{
			bool		isnull;
			Datum		d = heap_getattr(tup, Anum_pg_db_role_setting_setconfig, RelationGetDescr(rel), &isnull);

			if (!isnull)
			{
				ArrayType  *arr = DatumGetArrayTypeP(d);
				Datum	   *elems;
				int			n,
							j;

				deconstruct_array_builtin(arr, TEXTOID, &elems, NULL, &n);
				for (j = 0; j < n; j++)
				{
					char	   *item = TextDatumGetCString(elems[j]);

					if (pg_strncasecmp(item, name, nlen) == 0 && item[nlen] == '=')
					{
						found = pstrdup(item + nlen + 1);
						*source = order[i].source;
					}
					pfree(item);
				}
			}
		}
		systable_endscan(scan);
	}
	table_close(rel, AccessShareLock);
	return found;
}

/*
 * What a session takes, for one of the two settings (issue 101, review M1 and M2).  A new session gets the highest of these that holds the setting: ALTER ROLE ... IN
 * DATABASE (DATABASE_USER), ALTER ROLE (USER), ALTER DATABASE (DATABASE), ALTER ROLE ALL (GLOBAL); below them what the server says (the file, the command line), and
 * above them what the session sets itself.  The refresh does the same and keeps three things for each setting:
 *   last_src  the source of the stored row that was applied (0: none, the value is the server's own);
 *   base      the value to go back to when the last stored row goes away: the server's own value, learned while no row applied; a session that started under a
 *             row does not know it and falls back to the default of the setting;
 * A stored value is applied at the source max(last_src, source of its row): a source that is lower than the one that holds the value now would be ignored, so a row
 * that was removed (the role row that gave way to the database row) could never be replaced; the label of the source stays the higher one, which only matters
 * for another stored row that comes later, and that one is applied at a source at least as high.  A value that the session set itself (SET, source session) keeps
 * winning, because it is higher than every source used here; the value is simply left as it is, and only the reset value moves.  RESET gives the refreshed stored value:
 * SetConfigOption moves the reset value along when its source is not lower than the one that set it, which max() makes sure of.  When no row applies and none
 * did, the setting is not touched at all (it may come from the file, ALTER SYSTEM or the command line), only its base is kept.
 */
typedef struct AvModeSlot
{
	const char *name;
	const char *dflt;
	GucSource	last_src;
	char	   *base;
	bool		inited;
} AvModeSlot;

static AvModeSlot av_mode_slots[2] = {
	{"kingres_shard.atomic_visibility", "off", 0, NULL, false},
	{"kingres_shard.atomic_visibility_scope", "autocommit", 0, NULL, false},
};

static void
av_mode_refresh_slot(AvModeSlot *slot, bool first)
{
	GucSource	src = PGC_S_DEFAULT;
	char	   *v = av_mode_stored(slot->name, &src);
	const char *reset = GetConfigOptionResetString(slot->name);

	if (first)
	{
		/* the start of the session applied what is stored now (or a moment ago): nothing to set, only what to remember */
		slot->last_src = v ? src : 0;
		slot->base = MemoryContextStrdup(TopMemoryContext, v ? slot->dflt : (reset ? reset : slot->dflt));
		slot->inited = true;
		return;
	}
	if (v == NULL)
	{
		if (slot->last_src == 0)
		{
			/* the server's own value (a reload may have changed it): remember it */
			char	   *nb = MemoryContextStrdup(TopMemoryContext, reset ? reset : slot->dflt);

			pfree(slot->base);
			slot->base = nb;
			return;
		}
		/* the last stored row is gone: back to the server's own value, at the source it was held at */
		(void) SetConfigOption(slot->name, slot->base, PGC_SUSET, slot->last_src);
		return;
	}
	if (src < slot->last_src)
		src = slot->last_src;
	slot->last_src = src;
	(void) SetConfigOption(slot->name, v, PGC_SUSET, src);
}

/* Call before the mode or the scope is read: once in each transaction it takes the stored settings of the database, as a new session would. */
void
kingres_shard_av_refresh_mode(void)
{
	TimestampTz ts;
	int64		now;
	uint64		epoch;
	bool		first;
	int			i;

	if (IsParallelWorker() || !IsTransactionState() || !OidIsValid(MyDatabaseId) || !IsNormalProcessingMode())
		return;
	ts = GetCurrentTransactionStartTimestamp();
	if (ts == av_mode_stamp)
		return;
	now = kingres_shard_mono_us();
	epoch = av_mode_epoch();
	first = !av_mode_slots[0].inited;
	av_mode_stamp = ts;
	if (!first && !av_mode_force && epoch == av_mode_epoch_seen && now - av_mode_scan_us < AV_MODE_RESCAN_US)
		return;
	av_mode_force = false;
	av_mode_scan_us = now;
	av_mode_epoch_seen = epoch;
	for (i = 0; i < 2; i++)
		av_mode_refresh_slot(&av_mode_slots[i], first);
}

void
kingres_shard_av_bump(KsAvCounter c, uint64 n)
{
	if (av_shared != NULL && c >= 0 && c < KS_AVC_NCOUNTERS)
		(void) pg_atomic_fetch_add_u64(&av_shared->counters[c], n);
}

uint64
kingres_shard_av_counter(KsAvCounter c)
{
	if (av_shared == NULL || c < 0 || c >= KS_AVC_NCOUNTERS)
		return 0;
	return pg_atomic_read_u64(&av_shared->counters[c]);
}

int64
kingres_shard_av_boot_id(void)
{
	return av_boot_id;
}

int64
kingres_shard_av_last_prepare_mono(void)
{
	return av_shared == NULL ? 0 : (int64) pg_atomic_read_u64(&av_shared->last_prepare_mono);
}

void
kingres_shard_av_note_enforce(void)
{
	if (av_shared != NULL)
		pg_atomic_write_u32(&av_shared->enforce_seen, 1);
}

bool
kingres_shard_av_enforce_seen(bool clear)
{
	bool		seen;

	if (av_shared == NULL)
		return false;
	seen = pg_atomic_read_u32(&av_shared->enforce_seen) != 0;
	if (clear)
		pg_atomic_write_u32(&av_shared->enforce_seen, 0);
	return seen;
}

/* Wt = 2 * (dtx_window + av_slop), in microseconds. */
int64
kingres_shard_av_wt_us(void)
{
	return (int64) 2 * ((int64) kingres_shard_dtx_window + kingres_shard_av_slop) * 1000;
}

/* A clock tick: the divergence of the boot clock from the monotonic clock, and the state of recovery (design 4.1 and 4.2). */
static void
av_tick(void)
{
	int64		boot;
	int64		mono;
	int64		div;
	bool		rec;
	struct timespec ts;

	if (av_shared == NULL)
		return;
	boot = kingres_shard_mono_us();
#if defined(CLOCK_MONOTONIC) && !defined(WIN32)
	if (clock_gettime(CLOCK_MONOTONIC, &ts) == 0)
		mono = (int64) ts.tv_sec * 1000000 + ts.tv_nsec / 1000;
	else
#endif
		mono = boot;
	div = boot - mono;
	rec = RecoveryInProgress();
	SpinLockAcquire(&av_shared->mutex);
	if (av_shared->have_div && (div - av_shared->div_prev > AV_CLOCK_JUMP_US || av_shared->div_prev - div > AV_CLOCK_JUMP_US))
	{
		/* a pause of the machine or a step of one of the clocks: the ages measured across it are unreliable (a node recovers by itself after Wt) */
		av_shared->anomaly_until = boot + kingres_shard_av_wt_us();
		av_shared->young_until = Max(av_shared->young_until, boot + kingres_shard_av_wt_us() + (int64) kingres_shard_dtx_window * 1000);
	}
	av_shared->div_prev = div;
	av_shared->have_div = true;
	if (rec)
		av_shared->seen_recovery = true;
	else if (av_shared->seen_recovery)
	{
		/* promoted: the node is young for Wt + dtx_window (design 4.2 and 5, H1) */
		av_shared->seen_recovery = false;
		av_shared->young_until = Max(av_shared->young_until, boot + kingres_shard_av_wt_us() + (int64) kingres_shard_dtx_window * 1000);
	}
	SpinLockRelease(&av_shared->mutex);
}

bool
kingres_shard_av_young(void)
{
	int64		now = kingres_shard_mono_us();
	int64		until;

	av_tick();
	if (av_shared == NULL)
		return true;
	SpinLockAcquire(&av_shared->mutex);
	until = av_shared->young_until;
	SpinLockRelease(&av_shared->mutex);
	return now < Max(until, av_start_us + kingres_shard_av_wt_us() + (int64) kingres_shard_dtx_window * 1000);
}

bool
kingres_shard_av_clock_anomaly(void)
{
	int64		now = kingres_shard_mono_us();
	int64		until;

	av_tick();
	if (av_shared == NULL)
		return false;
	SpinLockAcquire(&av_shared->mutex);
	until = av_shared->anomaly_until;
	SpinLockRelease(&av_shared->mutex);
	return now < until;
}

void
kingres_shard_av_watch_main(Datum main_arg)
{
	pqsignal(SIGHUP, SignalHandlerForConfigReload);
	pqsignal(SIGTERM, die);
	BackgroundWorkerUnblockSignals();
	for (;;)
	{
		av_tick();
		(void) WaitLatch(MyLatch, WL_LATCH_SET | WL_TIMEOUT | WL_EXIT_ON_PM_DEATH, 100, PG_WAIT_EXTENSION);
		ResetLatch(MyLatch);
		CHECK_FOR_INTERRUPTS();
		if (ConfigReloadPending)
		{
			ConfigReloadPending = false;
			ProcessConfigFile(PGC_SIGHUP);
		}
	}
}

void
kingres_shard_av_register_watcher(void)
{
	BackgroundWorker bgw;

	memset(&bgw, 0, sizeof(bgw));
	bgw.bgw_flags = BGWORKER_SHMEM_ACCESS;
	bgw.bgw_start_time = BgWorkerStart_ConsistentState;
	bgw.bgw_restart_time = 5;
	snprintf(bgw.bgw_library_name, BGW_MAXLEN, "kingres_shard");
	snprintf(bgw.bgw_function_name, BGW_MAXLEN, "kingres_shard_av_watch_main");
	snprintf(bgw.bgw_name, BGW_MAXLEN, "kingres_shard atomic visibility watcher");
	snprintf(bgw.bgw_type, BGW_MAXLEN, "kingres_shard atomic visibility watcher");
	RegisterBackgroundWorker(&bgw);
}

/* ------------------------------------------------------------------------
 * The writer side
 * ---------------------------------------------------------------------- */

bool
kingres_shard_av_recording(void)
{
	kingres_shard_av_refresh_mode();
	return kingres_shard_av_mode != KS_AV_OFF;
}

char *
kingres_shard_av_parts_component(const int *groups, int ngroups)
{
	StringInfoData buf;
	int			i;

	initStringInfo(&buf);
	appendStringInfoChar(&buf, 'p');
	for (i = 0; i < ngroups; i++)
		appendStringInfo(&buf, "%s%d", i > 0 ? "." : "", groups[i]);
	return buf.data;
}

char *
kingres_shard_av_parts_literal(const int *groups, int ngroups)
{
	StringInfoData buf;
	int			i;

	initStringInfo(&buf);
	appendStringInfoChar(&buf, '{');
	for (i = 0; i < ngroups; i++)
		appendStringInfo(&buf, "%s%d", i > 0 ? "," : "", groups[i]);
	appendStringInfoChar(&buf, '}');
	return buf.data;
}

/* The text of seams document 3 and the first 32 hexadecimal digits of its SHA-256. */
static void
av_hash_of(bool record, int64 window_ms, int64 slop_ms, int64 retention_ms, const char *action, char *out33)
{
	StringInfoData text;
	uint8		digest[PG_SHA256_DIGEST_LENGTH];
	pg_cryptohash_ctx *ctx;
	int			i;

	initStringInfo(&text);
	appendStringInfo(&text,
					 "kingres-av-settings/3\nrecord=%s\ndtx_window_ms=" INT64_FORMAT "\nav_slop_ms=" INT64_FORMAT
					 "\ndtx_member_retention_ms=" INT64_FORMAT "\ndtx_window_action=%s\n",
					 record ? "on" : "off", window_ms, slop_ms, retention_ms, action);
	ctx = pg_cryptohash_create(PG_SHA256);
	if (ctx == NULL ||
		pg_cryptohash_init(ctx) < 0 ||
		pg_cryptohash_update(ctx, (const uint8 *) text.data, text.len) < 0 ||
		pg_cryptohash_final(ctx, digest, sizeof(digest)) < 0)
		elog(ERROR, "could not hash the settings of atomic visibility");
	pg_cryptohash_free(ctx);
	for (i = 0; i < 16; i++)
		snprintf(out33 + 2 * i, 3, "%02x", digest[i]);
	pfree(text.data);
}

void
kingres_shard_av_settings_hash(bool record, char *out33)
{
	av_hash_of(record, kingres_shard_dtx_window, kingres_shard_av_slop, kingres_shard_dtx_member_retention,
			   kingres_shard_dtx_window_action == KS_AV_ACTION_ROLLBACK ? "rollback" : "count", out33);
}

/* The expected hash of av_cluster as last pushed to this node, or NULL (the table is empty). */
static char *
av_expected_hash(void)
{
	Oid			relid = kingres_shard_catalog_relid("av_cluster");
	Relation	rel;
	TableScanDesc scan;
	HeapTuple	tup;
	Snapshot	snap;
	char	   *result = NULL;

	if (!OidIsValid(relid))
		return NULL;
	snap = RegisterSnapshot(GetLatestSnapshot());
	rel = table_open(relid, AccessShareLock);
	scan = KS_TABLE_BEGINSCAN(rel, snap, 0, NULL);
	while ((tup = heap_getnext(scan, ForwardScanDirection)) != NULL)
	{
		bool		isnull;
		Datum		d = heap_getattr(tup, 3, RelationGetDescr(rel), &isnull);

		if (!isnull)
			result = TextDatumGetCString(d);
		break;
	}
	table_endscan(scan);
	table_close(rel, AccessShareLock);
	UnregisterSnapshot(snap);
	return result;
}

void
kingres_shard_av_check_origin(void)
{
	char		mine[33];
	char	   *want;

	kingres_shard_av_refresh_mode();
	if (kingres_shard_av_mode != KS_AV_OBSERVE && kingres_shard_av_mode != KS_AV_ENFORCE)
		return;
	kingres_shard_av_settings_hash(true, mine);
	want = av_expected_hash();
	if (want == NULL || strcmp(want, mine) != 0)
		ereport(ERROR,
				(errcode(ERRCODE_KINGRES_AV_EVIDENCE_MISSING),
				 errmsg("this node does not start a distributed transaction: its settings for atomic visibility are not the ones the cluster expects"),
				 errdetail("The settings hash of this node is %s and the expected one is %s.", mine, want == NULL ? "(none pushed)" : want),
				 errhint("kingresd sets the same record, dtx_window, av_slop, dtx_member_retention and dtx_window_action on every node before it switches a database to observe or enforce; repeat the transaction when that is done.")));
}

/* Insert one member row in the transaction that is running (heap API: the role of the transaction needs no privilege on the table). */
static void
av_insert_member(const char *dtx_id, const int *groups, int ngroups)
{
	Oid			relid = kingres_shard_catalog_relid("dtx_member");
	Relation	rel;
	Datum		values[5];
	bool		nulls[5] = {false, false, false, false, false};
	Datum	   *elems;
	HeapTuple	tup;
	int			i;

	if (!OidIsValid(relid))
		ereport(ERROR,
				(errcode(ERRCODE_KINGRES_AV_EVIDENCE_MISSING),
				 errmsg("the table kingres.dtx_member does not exist"),
				 errhint("Run ALTER EXTENSION kingres_shard UPDATE.")));
	elems = palloc(sizeof(Datum) * Max(ngroups, 1));
	for (i = 0; i < ngroups; i++)
		elems[i] = Int32GetDatum(groups[i]);
	values[0] = CStringGetTextDatum(dtx_id);
	values[1] = PointerGetDatum(construct_array_builtin(elems, ngroups, INT4OID));
	values[2] = FullTransactionIdGetDatum(GetTopFullTransactionId());
	values[3] = Int64GetDatum(av_boot_id);
	values[4] = Int64GetDatum(kingres_shard_mono_us());
	PushActiveSnapshot(GetTransactionSnapshot());
	rel = table_open(relid, RowExclusiveLock);
	tup = heap_form_tuple(RelationGetDescr(rel), values, nulls);
	CatalogTupleInsert(rel, tup);
	heap_freetuple(tup);
	table_close(rel, NoLock);
	PopActiveSnapshot();
	/* the mark of the report (design 4.1, last-prepare mark): set by every participant, the origin included (M7) */
	if (av_shared != NULL)
	{
		uint64		now = (uint64) kingres_shard_mono_us();
		uint64		old = pg_atomic_read_u64(&av_shared->last_prepare_mono);

		/* the mark only moves forward, whatever the order of the writers (L4) */
		while (old < now && !pg_atomic_compare_exchange_u64(&av_shared->last_prepare_mono, &old, now))
			;
	}
}

void
kingres_shard_av_record_local(const char *dtx_id, const int *groups, int ngroups)
{
	av_insert_member(dtx_id, groups, ngroups);
}

void
kingres_shard_av_window_check(int64 started_us, int64 ended_us)
{
	int64		span = ended_us - started_us;

	if (span <= (int64) kingres_shard_dtx_window * 1000)
		return;
	kingres_shard_av_bump(KS_AVC_WINDOW_OVERRUN, 1);
	if (av_shared != NULL)
		pg_atomic_write_u64(&av_shared->last_overrun_mono, (uint64) ended_us);
	if (kingres_shard_av_recording() && (kingres_shard_av_mode == KS_AV_ENFORCE || kingres_shard_dtx_window_action == KS_AV_ACTION_ROLLBACK))
		ereport(ERROR,
				(errcode(ERRCODE_KINGRES_AV_UNAVAILABLE),
				 errmsg("the prepare phase of this distributed transaction took %d ms, longer than kingres_shard.dtx_window (%d ms)",
						(int) (span / 1000), kingres_shard_dtx_window),
				 errdetail("The transaction was rolled back before its decision was written, so it is not committed anywhere (kingres_shard.dtx_window_action = rollback)."),
				 errhint("Repeat the transaction; if it keeps happening a participant is too slow to prepare in time.")));
}

/* ------------------------------------------------------------------------
 * SQL functions
 * ---------------------------------------------------------------------- */

/*
 * M5, second form: a member row is accepted only with the keyed tag of its dtx_id, made with the secret of the cluster (the tag the names of the prepared transactions carry,
 * forward_auth.c): the origin passes it in the batch of the PREPARE.  A session that does not have the key (a user whose statement runs in a session that another
 * node opened, which can set every user setting) cannot write the row of a transaction it did not start.  The participants in the array must be the ones the name says.
 */
/* the tags are compared in constant time: the answer does not say how many characters were right */
static bool
av_ct_equal(const char *a, const char *b)
{
	size_t		la = strlen(a);
	size_t		lb = strlen(b);
	size_t		i;
	unsigned char diff = (la != lb);

	for (i = 0; i < KS_GID_TAG_CHARS; i++)
		diff |= (unsigned char) ((i < la ? a[i] : 0) ^ (i < lb ? b[i] : 0));
	return diff == 0;
}

static void
av_record_check_tag(const char *dtx_id, const char *tag, ArrayType *arr)
{
	char		want[KS_GID_TAG_CHARS + 1];
	char	   *copy;
	char	   *tok[7];
	char	   *p;
	int			n = 0;
	int			i;
	int			ng;
	bool		ok;

	{
		char		prev[KS_GID_TAG_CHARS + 1];
		bool		ok_cur = kingres_shard_gid_tag(dtx_id, want) && av_ct_equal(want, tag);
		bool		ok_prev = kingres_shard_gid_tag_previous(dtx_id, prev) && av_ct_equal(prev, tag);

		if (!(ok_cur | ok_prev))
			ereport(ERROR,
					(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
					 errmsg("the member row is not of a distributed transaction of this cluster")));
	}
	/* the name is kingres_h<og>_<tli>_<pid>_<xid>_p<g1>.<g2>...: the array holds those groups, in that order */
	copy = pstrdup(dtx_id);
	p = copy;
	while (n < 7)
	{
		tok[n++] = p;
		p = strchr(p, '_');
		if (p == NULL)
			break;
		*p++ = '\0';
	}
	ok = (n == 6 && tok[5][0] == 'p');
	ng = ArrayGetNItems(ARR_NDIM(arr), ARR_DIMS(arr));
	if (ok)
	{
		const char *q = tok[5] + 1;

		for (i = 0; ok && i < ng; i++)
		{
			char	   *end;
			long		v = strtol(q, &end, 10);

			ok = (end != q && v == ((int32 *) ARR_DATA_PTR(arr))[i] && (i == ng - 1 ? *end == '\0' : *end == '.'));
			q = end + 1;
		}
	}
	if (!ok)
		ereport(ERROR,
				(errcode(ERRCODE_INVALID_PARAMETER_VALUE),
				 errmsg("the participants of the member row are not the ones of its name")));
}

/* kingres.internal_av_record(dtx_id text, parts int[], tag text): the member row of a participant, in its transaction, just before its PREPARE TRANSACTION. */
Datum
kingres_internal_av_record(PG_FUNCTION_ARGS)
{
	char	   *dtx_id = text_to_cstring(PG_GETARG_TEXT_PP(0));
	ArrayType  *arr = PG_GETARG_ARRAYTYPE_P(1);
	int		   *groups;
	int			n;
	int			i;

	if (!superuser() && !kingres_shard_session_node_proven())
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied for function internal_av_record")));
	if (strncmp(dtx_id, "kingres_h", 9) != 0 || ARR_NDIM(arr) != 1 || ARR_HASNULL(arr) || ARR_ELEMTYPE(arr) != INT4OID)
		ereport(ERROR,
				(errcode(ERRCODE_INVALID_PARAMETER_VALUE),
				 errmsg("not the member of a distributed transaction")));
	av_record_check_tag(dtx_id, text_to_cstring(PG_GETARG_TEXT_PP(2)), arr);
	n = ArrayGetNItems(ARR_NDIM(arr), ARR_DIMS(arr));
	groups = palloc(sizeof(int) * Max(n, 1));
	for (i = 0; i < n; i++)
		groups[i] = ((int32 *) ARR_DATA_PTR(arr))[i];
	av_insert_member(dtx_id, groups, n);
	PG_RETURN_VOID();
}

Datum
kingres_internal_av_counter(PG_FUNCTION_ARGS)
{
	int32		which = PG_GETARG_INT32(0);

	if (which < 0 || which >= KS_AVC_NCOUNTERS)
		ereport(ERROR, (errcode(ERRCODE_INVALID_PARAMETER_VALUE), errmsg("no such counter")));
	PG_RETURN_INT64((int64) kingres_shard_av_counter((KsAvCounter) which));
}

Datum
kingres_internal_av_young(PG_FUNCTION_ARGS)
{
	PG_RETURN_BOOL(kingres_shard_av_young());
}

Datum
kingres_internal_av_clock_anomaly(PG_FUNCTION_ARGS)
{
	PG_RETURN_BOOL(kingres_shard_av_clock_anomaly());
}

/* kingres.internal_av_last_overrun_age_ms(): NULL when this instance has counted none. */
Datum
kingres_internal_av_last_overrun_age_ms(PG_FUNCTION_ARGS)
{
	uint64		last = av_shared == NULL ? 0 : pg_atomic_read_u64(&av_shared->last_overrun_mono);

	if (last == 0)
		PG_RETURN_NULL();
	PG_RETURN_INT64(Max(0, (kingres_shard_mono_us() - (int64) last) / 1000));
}

/* kingres.internal_av_last_prepare_us(): the mark of the last member row written here, 0 when none since the start. */
Datum
kingres_internal_av_last_prepare_us(PG_FUNCTION_ARGS)
{
	PG_RETURN_INT64(kingres_shard_av_last_prepare_mono());
}

/*
 * kingres.internal_av_horizon() returns xid8: the oldest transaction id that some open snapshot of this node (a backend, a slot, a feedback
 * of a standby) can still see as running: what vacuum may not remove below (design 4.1, F1).  A member row whose xid is below it has been
 * seen as committed or aborted by every snapshot that exists here now, and by every later one.
 */
Datum
kingres_internal_av_horizon(PG_FUNCTION_ARGS)
{
	TransactionId xid = GetOldestNonRemovableTransactionId(NULL);

	PG_RETURN_UINT64(U64FromFullTransactionId(FullTransactionIdFromAllowableAt(ReadNextFullTransactionId(), xid)));
}

/*
 * May this session read the evidence?  The check is of the SESSION, not of the current role: the functions that read it are SECURITY DEFINER, and in them
 * the current role is their owner, a superuser.  So: the session user is a superuser (the tasks of kingresd), the session was opened by another node
 * (the helper sessions of a reader, proven by forward_auth.c), or the reader of this backend is calling (kingres_shard_av_reader_scope, set by atomic_read.c
 * around its own SPI calls for the local group).
 */
static bool av_in_reader = false;

void
kingres_shard_av_reader_scope(bool on)
{
	av_in_reader = on;
}

bool
kingres_shard_av_session_ok(void)
{
	return av_in_reader || superuser_arg(GetSessionUserId()) || kingres_shard_session_node_proven();
}

/* kingres.internal_av_session_ok() */
PG_FUNCTION_INFO_V1(kingres_internal_av_session_ok);

Datum
kingres_internal_av_session_ok(PG_FUNCTION_ARGS)
{
	PG_RETURN_BOOL(kingres_shard_av_session_ok());
}

/*
 * The origin has committed locally and is about to send the COMMIT PREPARED of the participants (design 4.1, H1).  When more than dtx_window has passed since its
 * first PREPARE, the rows of the participants are older than the bound the readers rely on, and a round of a reader that straddles this commit could be accepted: the
 * origin then waits av_slop before the participants commit, so that such a round is longer than the slop and is refused.  Counted.
 */
void
kingres_shard_av_after_decision(int64 started_us)
{
	int64		now = kingres_shard_mono_us();
	int64		deadline;
	int64		left;

	if (!kingres_shard_av_recording() || started_us == 0 || now - started_us <= (int64) kingres_shard_dtx_window * 1000)
		return;
	kingres_shard_av_bump(KS_AVC_COMMIT_OVERRUN, 1);
	/*
	 * The wait holds the row locks of the participants (their transactions are prepared) and cannot be cancelled: the transaction is committed here, nothing may
	 * throw.  It is a wait on the latch so that the death of the postmaster ends it; an interrupt that arrives stays pending and is taken at the next check.
	 */
	deadline = now + (int64) kingres_shard_av_slop * 1000;
	while ((left = deadline - kingres_shard_mono_us()) > 0)
	{
		(void) WaitLatch(MyLatch, WL_LATCH_SET | WL_TIMEOUT | WL_EXIT_ON_PM_DEATH, Max(1, (long) (left / 1000)), PG_WAIT_EXTENSION);
		ResetLatch(MyLatch);
	}
}

/*
 * How long ago did recovery first see the decision of this gid as committed, in milliseconds (0 the first time).  Recovery in a database that records leaves a gid
 * alone until av_slop has passed since then: the origin itself waits av_slop after its commit when its commit was slow (H1), and recovery must not undo that wait.  The
 * time is taken at the first sighting, after the decision was visible, so it is never earlier than the commit (M-A).
 */
int64
kingres_shard_av_decision_age_ms(const char *gid)
{
	uint64		h = DatumGetUInt64(hash_any_extended((const unsigned char *) gid, strlen(gid), 0x8f1bbcdc));
	int64		now = kingres_shard_mono_us();
	int64		keep_us = (int64) 2 * kingres_shard_av_slop * 1000;
	int64		age = 0;
	int			i;
	int			free_slot = -1;
	int			old_slot = -1;
	bool		found = false;

	if (av_shared == NULL || av_sights == NULL)
		return 1 << 30;
	SpinLockAcquire(&av_shared->mutex);
	for (i = 0; i < av_nsights; i++)
	{
		if (av_sights[i].time == 0)
		{
			if (free_slot < 0)
				free_slot = i;
			continue;
		}
		if (av_sights[i].hash == h)
		{
			age = (now - av_sights[i].time) / 1000;
			found = true;
			break;
		}
		/* a slot may be taken over only when its entry is older than 2 * av_slop: it has been through its wait and its gid is committed (or gone) by now */
		if (now - av_sights[i].time > keep_us && (old_slot < 0 || av_sights[i].time < av_sights[old_slot].time))
			old_slot = i;
	}
	if (!found)
	{
		/*
		 * An entry that is younger than 2 * av_slop is never evicted: a table that is full of waiting gids must not forget the ones that are about to be
		 * released (a pass that evicted them would start their wait again for ever).  When no slot can be had the new gid is not recorded and waits: it is
		 * recorded by a later pass, when the ones ahead of it have been released and have aged.
		 */
		int			slot = (free_slot >= 0) ? free_slot : old_slot;

		if (slot >= 0)
		{
			av_sights[slot].hash = h;
			av_sights[slot].time = now;
		}
	}
	SpinLockRelease(&av_shared->mutex);
	return age;
}
