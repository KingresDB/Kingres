/*-------------------------------------------------------------------------
 *
 * xgate.c
 *	  The group gates of kingres_shard.serializable_across_groups = enforce
 *	  (issue 99, ADR 0085; design/serializable-across-groups-issue99.md).
 *
 * A SERIALIZABLE transaction that works on more than one shard group (a cross-group transaction, CG) takes one gate on every
 * group it works on and keeps it until its branch on that group has ended.  The gate is an exclusive heavyweight lock on the
 * one-row table kingres.xg_gate of the group's primary, followed by a bump of its epoch row by kingres.xg_enter().  Two
 * cross-group transactions that share a group never overlap there, and a branch whose snapshot is older than the commit of
 * another gate holder fails with 40001 when it bumps (the late check).
 *
 * A branch takes its gate before its snapshot (a fresh gate) when it begins on a second or later group, or when the
 * transaction declared itself cross-group with SET LOCAL kingres_shard.cross_group = on as its first statement.  A branch that
 * already has its snapshot (the first group reached, the origin's own group without the hint) takes the gate late: the lock
 * without waiting, then the bump with the check.
 *
 * What is here: the state of the transaction (the groups reached, the gates, the doom), the local gate, the hint and the
 * refusals (ProcessUtility), the choice of fresh or late for a remote branch (node_conn.c sends the statements), the SQL
 * function kingres.xg_enter(), the counters.  Every remote branch of a user statement begins in kingres_shard_begin_xact,
 * which asks kingres_shard_xg_branch_begin: that is the one choke point.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/xgate.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/parallel.h"
#include "access/htup_details.h"
#include "access/table.h"
#include "access/tableam.h"
#include "access/xact.h"
#include "catalog/namespace.h"
#include "catalog/pg_class.h"
#include "executor/tuptable.h"
#include "funcapi.h"
#include "miscadmin.h"
#include "nodes/parsenodes.h"
#include "port/atomics.h"
#include "storage/ipc.h"
#include "storage/lmgr.h"
#include "storage/lock.h"
#include "storage/proc.h"
#include "storage/shmem.h"
#include "tcop/utility.h"
#include "utils/acl.h"
#include "utils/builtins.h"
#include "utils/guc.h"
#include "utils/lsyscache.h"
#include "utils/rel.h"
#include "utils/snapmgr.h"
#include "utils/timestamp.h"

#include "catalog.h"
#include "kingres_shard.h"
#include "node_conn.h"
#include "ser_guard.h"
#include "xgate.h"

PG_FUNCTION_INFO_V1(kingres_xg_enter);
PG_FUNCTION_INFO_V1(kingres_xg_counters);
PG_FUNCTION_INFO_V1(kingres_xg_epoch);

int			kingres_shard_xg_gate_timeout = 5000;

/* The wait that is used: the setting, but below node_timeout so that a node that waits for a gate is not taken for a lost one. */
static int
gate_wait_ms(void)
{
	int			ms = kingres_shard_xg_gate_timeout;

	if (kingres_shard_node_timeout > 0 && ms > kingres_shard_node_timeout * 1000 - 500)
		ms = Max(kingres_shard_node_timeout * 1000 - 500, 100);
	return ms;
}
int			kingres_shard_xg_idle_timeout = 60000;
bool		kingres_shard_xg_cross_group = false;

/* ------------------------------------------------------------------------
 * Counters (shared memory of the node; the events of every backend)
 * ------------------------------------------------------------------------ */
enum
{
	XGC_GATES,					/* gates taken (fresh and late) */
	XGC_LATE,					/* late gates taken */
	XGC_CHECK_FAIL,				/* a late check failed: another gate holder committed after the snapshot */
	XGC_BUSY,					/* a late gate was busy */
	XGC_TIMEOUT,				/* a fresh gate wait ended by xg_gate_timeout */
	XGC_DOOMED,					/* transactions doomed */
	XGC_REFUSALS,				/* refusals (0A000, 42501) */
	XGC_UNGATED,				/* sessions of an enforce transaction that took no gate (read helpers) */
	XGC_LONGEST_WAIT,			/* the longest wait for a gate, ms */
	XGC_N
};

typedef struct XgShared
{
	pg_atomic_uint64 c[XGC_N];
} XgShared;

static XgShared *xg_shared = NULL;
static shmem_request_hook_type prev_shmem_request_hook = NULL;
static shmem_startup_hook_type prev_shmem_startup_hook = NULL;
static ProcessUtility_hook_type prev_ProcessUtility = NULL;

static void
xg_count(int which)
{
	if (xg_shared != NULL)
		(void) pg_atomic_fetch_add_u64(&xg_shared->c[which], 1);
}

static void
xg_note_wait(int64 ms)
{
	uint64		old;

	if (xg_shared == NULL || ms <= 0)
		return;
	old = pg_atomic_read_u64(&xg_shared->c[XGC_LONGEST_WAIT]);
	while ((uint64) ms > old)
	{
		if (pg_atomic_compare_exchange_u64(&xg_shared->c[XGC_LONGEST_WAIT], &old, (uint64) ms))
			break;
	}
}

static void
xg_shmem_request(void)
{
	if (prev_shmem_request_hook)
		prev_shmem_request_hook();
	RequestAddinShmemSpace(MAXALIGN(sizeof(XgShared)));
}

static void
xg_shmem_startup(void)
{
	bool		found;
	int			i;

	if (prev_shmem_startup_hook)
		prev_shmem_startup_hook();
	xg_shared = ShmemInitStruct("kingres_shard cross-group gate", sizeof(XgShared), &found);
	if (!found)
		for (i = 0; i < XGC_N; i++)
			pg_atomic_init_u64(&xg_shared->c[i], 0);
}

/* ------------------------------------------------------------------------
 * The state of the transaction
 * ------------------------------------------------------------------------ */
typedef struct XgBranch
{
	int			group;
	KsConn	   *kc;				/* NULL: the local group */
	bool		gated;
	int			gate_level;		/* the nesting level the gate was taken at: a lock of a subtransaction that rolls back is gone */
} XgBranch;

static XgBranch *branches = NULL;
static int	nbranches = 0;
static int	maxbranches = 0;
static bool cg = false;			/* the transaction works on two groups, or declared itself cross-group */
static bool hint_done = false;
static bool doomed = false;
static char doom_reason[160];
static bool stmt_seen = false;	/* a statement that may have taken the snapshot has started */
static TransactionId bumped_xid = InvalidTransactionId;
static int64 bumped_epoch = 0;
static int	saved_idle_timeout = -1;

static void
xg_reset(void)
{
	nbranches = 0;
	cg = false;
	hint_done = false;
	doomed = false;
	doom_reason[0] = '\0';
	stmt_seen = false;
	bumped_xid = InvalidTransactionId;
	if (saved_idle_timeout >= 0)
	{
		IdleInTransactionSessionTimeout = saved_idle_timeout;
		saved_idle_timeout = -1;
	}
}

static void check_doom(void);

static void
xg_xact_callback(XactEvent event, void *arg)
{
	switch (event)
	{
		case XACT_EVENT_PRE_COMMIT:
		case XACT_EVENT_PRE_PREPARE:
			/* a doomed transaction never commits, with or without a session to another node */
			check_doom();
			break;
		case XACT_EVENT_COMMIT:
		case XACT_EVENT_PARALLEL_COMMIT:
		case XACT_EVENT_PREPARE:
		case XACT_EVENT_ABORT:
		case XACT_EVENT_PARALLEL_ABORT:
			xg_reset();
			break;
		default:
			break;
	}
}

static void
doom(const char *reason)
{
	if (!doomed)
	{
		doomed = true;
		xg_count(XGC_DOOMED);
	}
	strlcpy(doom_reason, reason, sizeof(doom_reason));
}

static void
xg_subxact_callback(SubXactEvent event, SubTransactionId mySubid, SubTransactionId parentSubid, void *arg)
{
	int			level;
	int			i;

	if (event != SUBXACT_EVENT_ABORT_SUB || nbranches == 0)
		return;
	/* nothing may be raised here: the flag is looked at by the next statement */
	level = GetCurrentTransactionNestLevel();
	for (i = 0; i < nbranches; i++)
		if (branches[i].gated && branches[i].gate_level >= level)
		{
			doom("a cross-group gate was lost with a rolled back savepoint");
			return;
		}
}

static void
check_doom(void)
{
	/* the invariant: a cross-group transaction has no ungated branch.  A step that failed half way (a role, a missing object, a cancel) and was caught by a savepoint leaves one; the transaction is then doomed, whatever the error was */
	if (cg && !doomed)
	{
		int			i;

		for (i = 0; i < nbranches; i++)
			if (!branches[i].gated)
			{
				doom("a branch of the cross-group transaction is not gated");
				break;
			}
	}
	if (doomed)
		ereport(ERROR,
				(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
				 errmsg("could not serialize access: %s", doom_reason),
				 errdetail("The cross-group SERIALIZABLE transaction can no longer be serialized; it can only be rolled back."),
				 errhint("Roll back and run the transaction again.")));
}

bool
kingres_shard_xg_active(void)
{
	return kingres_shard_ser_xact_mode() == KS_SER_ENFORCE;
}

void
kingres_shard_xg_statement_start(void)
{
	if (IsParallelWorker())
		return;
	if (kingres_shard_ser_xact_mode() != KS_SER_ENFORCE)
		return;
	stmt_seen = true;
	check_doom();
}

static XgBranch *
find_branch(int group)
{
	int			i;

	for (i = 0; i < nbranches; i++)
		if (branches[i].group == group)
			return &branches[i];
	return NULL;
}

static XgBranch *
add_branch(int group, KsConn *kc)
{
	XgBranch   *b;

	if (nbranches >= maxbranches)
	{
		int			n = maxbranches == 0 ? 16 : maxbranches * 2;

		if (branches == NULL)
			branches = MemoryContextAlloc(TopMemoryContext, sizeof(XgBranch) * n);
		else
			branches = repalloc(branches, sizeof(XgBranch) * n);
		maxbranches = n;
	}
	b = &branches[nbranches++];
	b->group = group;
	b->kc = kc;
	b->gated = false;
	b->gate_level = 0;
	return b;
}

/* What the mode refuses, with SQLSTATE 0A000, counted. */
static void
refuse(const char *msg, const char *hint)
{
	xg_count(XGC_REFUSALS);
	ereport(ERROR,
			(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
			 errmsg_internal("%s", msg),
			 hint ? errhint("%s", hint) : 0));
}

static bool
local_group(int *group)
{
	/* quiet: a load of the cache must not take the snapshot before the gate (S2 of the design found that it does) */
	const KsCatalog *cat = kingres_shard_catalog_quiet();

	if (!cat->present || cat->local_group_id < 0)
		return false;
	*group = cat->local_group_id;
	return true;
}

static Oid
gate_relid(void)
{
	Oid			ns = get_namespace_oid(KINGRES_SHARD_SCHEMA, true);
	Oid			rel = OidIsValid(ns) ? get_relname_relid("xg_gate", ns) : InvalidOid;

	if (!OidIsValid(rel))
		refuse("the gate objects of kingres_shard.serializable_across_groups = enforce do not exist on this node",
			   "Run ALTER EXTENSION kingres_shard UPDATE on every node (kingres_shard 0.15 or later).");
	return rel;
}

/* The role of the operator's choice that may run cross-group transactions (question 10 of the design). */
static void
check_role(void)
{
	Oid			role;

	if (superuser())
		return;
	role = get_role_oid("kingres_cross_group", true);
	if (OidIsValid(role) && has_privs_of_role(GetUserId(), role))
		return;
	xg_count(XGC_REFUSALS);
	ereport(ERROR,
			(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
			 errmsg("permission denied: a cross-group SERIALIZABLE transaction needs the role kingres_cross_group"),
			 errhint("GRANT kingres_cross_group TO %s on every node, or use a lower isolation level.", GetUserNameFromId(GetUserId(), false))));
}

/* ------------------------------------------------------------------------
 * The epoch bump (the C core of kingres.xg_enter(), also called by the local gate)
 *
 * A non-MVCC scan finds the latest committed version of the one row (SnapshotSelf): it takes no SIREAD lock (X1).  The
 * version must be visible to the snapshot of this transaction: when it is not, another gate holder committed here after the
 * snapshot, and the transaction fails with 40001 (the late check, X2).  Then the row is updated, epoch + 1.  Must hold the gate
 * lock.  Done once per top transaction.
 * ------------------------------------------------------------------------ */
static int64
xg_bump(Oid relid)
{
	Relation	rel;
	TupleTableSlot *slot;
	TableScanDesc scan;
	Snapshot	txsnap;
	bool		found = false;
	bool		visible = false;
	ItemPointerData tid;
	int64		epoch = 0;
	TransactionId top;

	top = GetTopTransactionIdIfAny();
	if (TransactionIdIsValid(bumped_xid) && TransactionIdEquals(bumped_xid, top))
		return bumped_epoch;

	if (!CheckRelationOidLockedByMe(relid, ExclusiveLock, false))
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
				 errmsg("the gate lock is not held"),
				 errhint("kingres.xg_enter() is part of the cross-group gate; it is called by kingres_shard, not by applications.")));

	/* the snapshot of the statement: in a transaction that is not READ COMMITTED it is the transaction snapshot; READ COMMITTED (a move) has no registered transaction snapshot */
	txsnap = ActiveSnapshotSet() ? GetActiveSnapshot() : GetTransactionSnapshot();
	rel = table_open(relid, NoLock);
	slot = table_slot_create(rel, NULL);
	scan = KS_TABLE_BEGINSCAN(rel, SnapshotSelf, 0, NULL);
	if (table_scan_getnextslot(scan, ForwardScanDirection, slot))
	{
		bool		isnull;

		found = true;
		tid = slot->tts_tid;
		epoch = DatumGetInt64(slot_getattr(slot, 2, &isnull));
		visible = table_tuple_satisfies_snapshot(rel, slot, txsnap);
	}
	table_endscan(scan);
	ExecDropSingleTupleTableSlot(slot);
	if (!found)
		ereport(ERROR,
				(errcode(ERRCODE_DATA_CORRUPTED),
				 errmsg("the gate row of kingres.xg_gate is missing")));
	if (!visible)
	{
		xg_count(XGC_CHECK_FAIL);
		table_close(rel, NoLock);
		ereport(ERROR,
				(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
				 errmsg("could not serialize access: a cross-group transaction committed here after the snapshot")));
	}
	{
		TupleTableSlot *nslot = MakeSingleTupleTableSlot(RelationGetDescr(rel), &TTSOpsVirtual);
		TU_UpdateIndexes ui;

		ExecClearTuple(nslot);
		nslot->tts_values[0] = Int32GetDatum(0);
		nslot->tts_isnull[0] = false;
		nslot->tts_values[1] = Int64GetDatum(epoch + 1);
		nslot->tts_isnull[1] = false;
		ExecStoreVirtualTuple(nslot);
		simple_table_tuple_update(rel, &tid, nslot, txsnap, &ui);
		ExecDropSingleTupleTableSlot(nslot);
	}
	table_close(rel, NoLock);
	bumped_xid = GetTopTransactionId();
	bumped_epoch = epoch + 1;
	return epoch + 1;
}

/* kingres.internal_xg_epoch(): the committed epoch of the gate, read with the non-MVCC scan of the bump so that it takes no SIREAD lock (a monitor in a SERIALIZABLE transaction must not make rw edges against the bumps; review finding L3). */
Datum
kingres_xg_epoch(PG_FUNCTION_ARGS)
{
	Oid			relid = gate_relid();
	Relation	rel = table_open(relid, AccessShareLock);
	TupleTableSlot *slot = table_slot_create(rel, NULL);
	TableScanDesc scan = KS_TABLE_BEGINSCAN(rel, SnapshotSelf, 0, NULL);
	int64		epoch = 0;

	if (table_scan_getnextslot(scan, ForwardScanDirection, slot))
	{
		bool		isnull;

		epoch = DatumGetInt64(slot_getattr(slot, 2, &isnull));
	}
	table_endscan(scan);
	ExecDropSingleTupleTableSlot(slot);
	table_close(rel, AccessShareLock);
	PG_RETURN_INT64(epoch);
}

/* kingres.xg_enter() returns bigint: the part of the remote branch (and of any session that holds the gate lock). */
Datum
kingres_xg_enter(PG_FUNCTION_ARGS)
{
	Oid			rel = gate_relid();
	int64		epoch = xg_bump(rel);

	PG_RETURN_INT64(epoch);
}

/* ------------------------------------------------------------------------
 * The local gate
 * ------------------------------------------------------------------------ */
static void
idle_bound(void)
{
	/* the origin session holds the gate while it sits idle in the transaction: its own idle bound (ends the session, 25P03) */
	if (kingres_shard_xg_idle_timeout > 0 && saved_idle_timeout < 0)
	{
		saved_idle_timeout = IdleInTransactionSessionTimeout;
		if (IdleInTransactionSessionTimeout == 0 || IdleInTransactionSessionTimeout > kingres_shard_xg_idle_timeout)
			IdleInTransactionSessionTimeout = kingres_shard_xg_idle_timeout;
	}
}

static void
local_gate(XgBranch *b, bool fresh)
{
	Oid			rel;
	int			group = b->group;
	TimestampTz t0 = GetCurrentTimestamp();

	PG_TRY();
	{
		rel = gate_relid();
		check_role();
	}
	PG_CATCH();
	{
		doom("the gate of the local group could not be taken");
		PG_RE_THROW();
	}
	PG_END_TRY();
	if (fresh)
	{
		int			save = LockTimeout;
		MemoryContext cxt = CurrentMemoryContext;

		LockTimeout = gate_wait_ms();
		PG_TRY();
		{
			LockRelationOid(rel, ExclusiveLock);
		}
		PG_CATCH();
		{
			ErrorData  *edata;

			LockTimeout = save;
			MemoryContextSwitchTo(cxt);
			edata = CopyErrorData();
			if (edata->sqlerrcode == ERRCODE_LOCK_NOT_AVAILABLE)
			{
				FlushErrorState();
				FreeErrorData(edata);
				xg_count(XGC_TIMEOUT);
				doom("the gate wait ended");
				ereport(ERROR,
						(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
						 errmsg("could not serialize access: waited %d ms for the cross-group gate of group %d", gate_wait_ms(), group),
						 errhint("Another cross-group transaction holds the gate; run this one again.")));
			}
			FreeErrorData(edata);
			doom("the gate wait failed");
			PG_RE_THROW();
		}
		PG_END_TRY();
		LockTimeout = save;
	}
	else if (!ConditionalLockRelationOid(rel, ExclusiveLock))
	{
		xg_count(XGC_BUSY);
		doom("the gate is busy");
		ereport(ERROR,
				(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
				 errmsg("could not serialize access: the cross-group gate of group %d is busy", group),
				 errdetail("A cross-group transaction holds the gate of this group, and this transaction took its snapshot before it."),
				 errhint("Run the transaction again; begin it with SET LOCAL kingres_shard.cross_group = on to take the gates before the snapshot.")));
	}
	/* the snapshot of a fresh branch is taken now, after the gate; the bump checks it in both cases */
	(void) GetTransactionSnapshot();
	PG_TRY();
	{
		(void) xg_bump(rel);
	}
	PG_CATCH();
	{
		doom("the late check of the cross-group gate failed");
		PG_RE_THROW();
	}
	PG_END_TRY();
	b->gated = true;
	b->gate_level = GetCurrentTransactionNestLevel();
	xg_count(XGC_GATES);
	if (!fresh)
		xg_count(XGC_LATE);
	xg_note_wait((GetCurrentTimestamp() - t0) / 1000);
	idle_bound();
}

/* ------------------------------------------------------------------------
 * Becoming a cross-group transaction
 * ------------------------------------------------------------------------ */
static void
refuse_read_only(void)
{
	if (XactReadOnly)
		refuse("a READ ONLY or DEFERRABLE SERIALIZABLE transaction cannot work on more than one shard group in enforce mode",
			   "Use READ WRITE, or REPEATABLE READ for reports.");
}

/* The second group is reached (or the hint is on): every branch that exists is gated late, in ascending group order, before anything goes to the new one. */
static void
become_cg(void)
{
	if (cg)
		return;
	refuse_read_only();
	cg = true;
	PG_TRY();
	{
		for (;;)
		{
			XgBranch   *next = NULL;
			int			i;
	
			for (i = 0; i < nbranches; i++)
				if (!branches[i].gated && (next == NULL || branches[i].group < next->group))
					next = &branches[i];
			if (next == NULL)
				break;
			if (next->kc == NULL)
				local_gate(next, false);
			else
				kingres_shard_xg_remote_late_gate(next->kc);
		}
	}
	PG_CATCH();
	{
		/* any error between the moment the transaction is cross-group and the moment every branch is gated dooms it */
		doom("a cross-group gate could not be taken");
		PG_RE_THROW();
	}
	PG_END_TRY();
}

void
kingres_shard_xg_reach_local(void)
{
	int			g;
	XgBranch   *b;

	if (!local_group(&g))
		return;
	check_doom();
	if (find_branch(g) != NULL)
		return;
	if (!cg && nbranches > 0)
		become_cg();
	b = add_branch(g, NULL);
	if (cg)
		local_gate(b, !stmt_seen);
}

bool
kingres_shard_xg_branch_begin(KsConn *kc)
{
	int			mode = kingres_shard_ser_xact_mode();
	int			g;
	XgBranch   *b;

	if (mode != KS_SER_ENFORCE)
		return false;
	if (kc->role != KS_CONN_TRANSACTION)
	{
		xg_count(XGC_UNGATED);
		return false;
	}
	check_doom();
	if (kc->new_node)
		refuse("a SERIALIZABLE transaction cannot work on a node that is being added in enforce mode",
			   "Add the node when no cross-group transaction needs it.");
	g = kingres_shard_ser_group_of_node(kc->node_id);
	if (g == KS_SER_NO_GROUP)
		refuse("the shard group of the node is not known, so its gate cannot be taken",
			   "Repeat the statement; the catalog is read again.");
	b = find_branch(g);
	if (b != NULL)
	{
		if (b->kc != kc)
			refuse("a cross-group SERIALIZABLE transaction cannot use two roles on one node",
				   "Do not switch the role (SET ROLE, SECURITY DEFINER) after the transaction reached a group.");
		/*
		 * The session of this branch was closed and begins again.  If the branch was gated, the gate went with the session: a new session would
		 * take a new snapshot after other transactions may have committed there, so the transaction ends here (review round 2, R2-3).
		 */
		if (b->gated)
		{
			doom("a gated branch of the cross-group transaction lost its session");
			ereport(ERROR,
					(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
					 errmsg("could not serialize access: the cross-group transaction lost its session to node %d and the gate with it", kc->node_id),
					 errhint("Run the transaction again.")));
		}
		b->gated = false;
	}
	else
	{
		if (!cg && nbranches > 0)
			become_cg();
		b = add_branch(g, kc);
	}
	return cg;
}

void
kingres_shard_xg_append_fresh_gate(StringInfo buf)
{
	appendStringInfo(buf, "; SET LOCAL lock_timeout = '%dms'", gate_wait_ms());
	appendStringInfoString(buf, "; LOCK TABLE " KINGRES_SHARD_SCHEMA ".xg_gate_lock IN EXCLUSIVE MODE; SELECT " KINGRES_SHARD_SCHEMA ".xg_enter(); RESET lock_timeout");
}

const char *
kingres_shard_xg_late_gate_sql(void)
{
	return "LOCK TABLE " KINGRES_SHARD_SCHEMA ".xg_gate_lock IN EXCLUSIVE MODE NOWAIT; SELECT " KINGRES_SHARD_SCHEMA ".xg_enter()";
}

void
kingres_shard_xg_branch_gated(KsConn *kc, bool fresh)
{
	int			i;

	for (i = 0; i < nbranches; i++)
		if (branches[i].kc == kc)
		{
			branches[i].gated = true;
			branches[i].gate_level = fresh ? 1 : GetCurrentTransactionNestLevel();
			break;
		}
	xg_count(XGC_GATES);
	if (!fresh)
		xg_count(XGC_LATE);
	/* every gated branch, local or not, holds a gate that an idle client keeps: the origin ends its own idle transaction (the remote sessions go with it) */
	idle_bound();
}

/* A gated branch of a cross-group transaction lost its session (the node went away, the connection broke): the gate is gone with it.  Dooms the transaction; the caller reports 40001. */
bool
kingres_shard_xg_branch_lost(KsConn *kc)
{
	int			i;

	if (!cg)
		return false;
	for (i = 0; i < nbranches; i++)
		if (branches[i].kc == kc && branches[i].gated)
		{
			doom("a gated branch of the cross-group transaction lost its session");
			return true;
		}
	return false;
}

void
kingres_shard_xg_gate_failed(KsConn *kc, bool fresh)
{
	MemoryContext errcxt;
	ErrorData  *edata;
	int			g = kingres_shard_ser_group_of_node(kc->node_id);
	int			code;

	/* called inside PG_CATCH, where the current context is ErrorContext: CopyErrorData needs another */
	errcxt = MemoryContextSwitchTo(TopTransactionContext);
	edata = CopyErrorData();
	code = edata->sqlerrcode;
	FreeErrorData(edata);
	MemoryContextSwitchTo(errcxt);
	doom("a cross-group gate could not be taken");
	if (code == ERRCODE_LOCK_NOT_AVAILABLE)
	{
		FlushErrorState();
		if (fresh)
		{
			xg_count(XGC_TIMEOUT);
			ereport(ERROR,
					(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
					 errmsg("could not serialize access: waited %d ms for the cross-group gate of group %d", gate_wait_ms(), g),
					 errhint("Another cross-group transaction holds the gate; run this one again.")));
		}
		xg_count(XGC_BUSY);
		ereport(ERROR,
				(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
				 errmsg("could not serialize access: the cross-group gate of group %d is busy", g),
				 errdetail("A cross-group transaction holds the gate of this group, and this transaction took its snapshot there before it."),
				 errhint("Run the transaction again; begin it with SET LOCAL kingres_shard.cross_group = on to take the gates before the snapshot.")));
	}
	if (code == ERRCODE_T_R_SERIALIZATION_FAILURE)
	{
		FlushErrorState();
		xg_count(XGC_CHECK_FAIL);
		ereport(ERROR,
				(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
				 errmsg("could not serialize access: a cross-group transaction committed on group %d after this transaction took its snapshot there", g),
				 errhint("Run the transaction again; begin it with SET LOCAL kingres_shard.cross_group = on to take the gates before the snapshot.")));
	}
	if (code == ERRCODE_INSUFFICIENT_PRIVILEGE)
	{
		FlushErrorState();
		xg_count(XGC_REFUSALS);
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied: a cross-group SERIALIZABLE transaction needs the role kingres_cross_group on group %d", g),
				 errhint("GRANT kingres_cross_group TO %s on every node.", GetUserNameFromId(GetUserId(), false))));
	}
	if (code == ERRCODE_UNDEFINED_TABLE || code == ERRCODE_UNDEFINED_FUNCTION || code == ERRCODE_UNDEFINED_OBJECT || code == ERRCODE_INVALID_SCHEMA_NAME)
	{
		FlushErrorState();
		xg_count(XGC_REFUSALS);
		ereport(ERROR,
				(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
				 errmsg("the gate objects of kingres_shard.serializable_across_groups = enforce do not exist on group %d", g),
				 errhint("Run ALTER EXTENSION kingres_shard UPDATE on every node (kingres_shard 0.15 or later).")));
	}
	/*
	 * A session that ended while the gate batch ran (the node went away, the connection broke): the transaction is doomed above and nothing was
	 * committed (this is before COMMIT), so the application runs it again (review round 2, R2-2).
	 */
	if ((code == ERRCODE_CONNECTION_FAILURE || code == ERRCODE_CONNECTION_EXCEPTION || code == ERRCODE_IDLE_IN_TRANSACTION_SESSION_TIMEOUT ||
		 code == ERRCODE_ADMIN_SHUTDOWN || code == ERRCODE_CRASH_SHUTDOWN) && PQstatus(kc->conn) != CONNECTION_OK)
	{
		FlushErrorState();
		ereport(ERROR,
				(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
				 errmsg("could not serialize access: the cross-group transaction lost its session to node %d while taking the gate", kc->node_id),
				 errhint("Run the transaction again.")));
	}
	/* anything else (a deadlock the detector ended, a node error of another kind): the caller re-throws it */
}

/* ------------------------------------------------------------------------
 * The hint, and the statements that reach the local group
 * ------------------------------------------------------------------------ */
static void
do_hint(void)
{
	int			g;
	XgBranch   *b;

	if (hint_done || !kingres_shard_xg_cross_group)
		return;
	if (kingres_shard_ser_xact_mode() != KS_SER_ENFORCE)
		return;
	hint_done = true;
	check_doom();
	become_cg();
	if (local_group(&g) && find_branch(g) == NULL)
	{
		b = add_branch(g, NULL);
		local_gate(b, !stmt_seen);
	}
}

/* The statements that take no snapshot and do not count as work (design 5.2). */
static bool
snapshot_free(Node *n)
{
	switch (nodeTag(n))
	{
		case T_TransactionStmt:
		case T_VariableSetStmt:
		case T_VariableShowStmt:
		case T_DiscardStmt:
		case T_ClosePortalStmt:
		case T_DeallocateStmt:
		case T_ListenStmt:
		case T_UnlistenStmt:
		case T_NotifyStmt:
		case T_PrepareStmt:
			return true;
		default:
			return false;
	}
}

/* A relation of a utility statement is a table of the user on this node's group: the local group is reached. */
static void
note_relation(RangeVar *rv)
{
	Oid			relid;
	char		relkind;
	char	   *nsp;
	bool		skip;
	Oid			nspid;

	if (rv == NULL)
		return;
	relid = RangeVarGetRelid(rv, NoLock, true);
	if (!OidIsValid(relid) || relid < FirstNormalObjectId)
		return;
	relkind = get_rel_relkind(relid);
	if (relkind != RELKIND_RELATION && relkind != RELKIND_PARTITIONED_TABLE && relkind != RELKIND_MATVIEW)
		return;
	nspid = get_rel_namespace(relid);
	nsp = get_namespace_name(nspid);
	skip = nsp == NULL || strcmp(nsp, KINGRES_SHARD_SCHEMA) == 0 || strncmp(nsp, "pg_toast", 8) == 0;
	if (nsp != NULL)
		pfree(nsp);
	if (skip)
		return;
	kingres_shard_xg_reach_local();
}

static void
note_utility_relations(Node *n)
{
	ListCell   *lc;

	switch (nodeTag(n))
	{
		case T_CopyStmt:
			note_relation(((CopyStmt *) n)->relation);
			break;
		case T_TruncateStmt:
			foreach(lc, ((TruncateStmt *) n)->relations)
				note_relation((RangeVar *) lfirst(lc));
			break;
		case T_LockStmt:
			foreach(lc, ((LockStmt *) n)->relations)
				note_relation((RangeVar *) lfirst(lc));
			break;
		case T_AlterTableStmt:
			note_relation(((AlterTableStmt *) n)->relation);
			break;
		case T_IndexStmt:
			note_relation(((IndexStmt *) n)->relation);
			break;
		default:
			break;
	}
}

static void
xg_ProcessUtility(PlannedStmt *pstmt, const char *queryString, bool readOnlyTree,
				  ProcessUtilityContext context, ParamListInfo params,
				  QueryEnvironment *queryEnv, DestReceiver *dest, QueryCompletion *qc)
{
	Node	   *n = pstmt->utilityStmt;
	bool		enforce = kingres_shard_ser_xact_mode() == KS_SER_ENFORCE;

	if (enforce)
	{
		bool		txn_stmt = IsA(n, TransactionStmt);

		/* a doomed transaction takes nothing but the end of the transaction (COMMIT fails at its pre-commit) */
		if (!txn_stmt)
			check_doom();
		if (!snapshot_free(n))
		{
			note_utility_relations(n);
			stmt_seen = true;
		}
	}

	if (prev_ProcessUtility)
		prev_ProcessUtility(pstmt, queryString, readOnlyTree, context, params, queryEnv, dest, qc);
	else
		standard_ProcessUtility(pstmt, queryString, readOnlyTree, context, params, queryEnv, dest, qc);

	/* the hint: SET [LOCAL] kingres_shard.cross_group = on as the first statement, and BEGIN with the session setting on */
	if (IsA(n, VariableSetStmt))
	{
		VariableSetStmt *v = (VariableSetStmt *) n;

		if (v->name != NULL && strcmp(v->name, "kingres_shard.cross_group") == 0 && IsTransactionBlock())
			do_hint();
	}
	else if (IsA(n, TransactionStmt))
	{
		TransactionStmt *t = (TransactionStmt *) n;

		if ((t->kind == TRANS_STMT_BEGIN || t->kind == TRANS_STMT_START) && kingres_shard_xg_cross_group)
			do_hint();
	}
}

/* Called at the top of the pre-commit of node_conn.c: a doomed transaction does not commit. */
void
kingres_shard_xg_precommit_check(void)
{
	if (doomed)
		check_doom();
}

/* ------------------------------------------------------------------------
 * Counters for kingres.xg_status()
 * ------------------------------------------------------------------------ */
Datum
kingres_xg_counters(PG_FUNCTION_ARGS)
{
	TupleDesc	tupdesc;
	Datum		values[XGC_N];
	bool		nulls[XGC_N];
	int			i;

	if (get_call_result_type(fcinfo, NULL, &tupdesc) != TYPEFUNC_COMPOSITE)
		elog(ERROR, "return type must be a row type");
	for (i = 0; i < XGC_N; i++)
	{
		values[i] = Int64GetDatum(xg_shared ? (int64) pg_atomic_read_u64(&xg_shared->c[i]) : 0);
		nulls[i] = false;
	}
	PG_RETURN_DATUM(HeapTupleGetDatum(heap_form_tuple(tupdesc, values, nulls)));
}

void
kingres_shard_xg_init(void)
{
	DefineCustomIntVariable("kingres_shard.xg_gate_timeout",
							"How long a cross-group SERIALIZABLE transaction waits for the gate of a group (enforce mode).",
							"A wait that ends by it fails with SQLSTATE 40001 and the transaction is run again.  The wait actually used is at most kingres_shard.node_timeout minus half a second.",
							&kingres_shard_xg_gate_timeout,
							5000, 1, 3600000,
							PGC_SUSET, GUC_UNIT_MS,
							NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.xg_idle_timeout",
							"How long a cross-group SERIALIZABLE transaction that holds gates may sit idle (enforce mode); 0 is no bound.",
							"An idle transaction holds the gates of every group it reached; it is ended after this bound.",
							&kingres_shard_xg_idle_timeout,
							60000, 0, 86400000,
							PGC_SUSET, GUC_UNIT_MS,
							NULL, NULL, NULL);
	DefineCustomBoolVariable("kingres_shard.cross_group",
							 "Declares the SERIALIZABLE transaction cross-group (enforce mode); issue it as the first statement of the transaction.",
							 "SET LOCAL kingres_shard.cross_group = on takes the local gate before the snapshot and makes every group the transaction reaches begin with its gate.  Without it the first group of a cross-group transaction is gated late and can fail with 40001.",
							 &kingres_shard_xg_cross_group,
							 false,
							 PGC_USERSET, 0,
							 NULL, NULL, NULL);
	prev_shmem_request_hook = shmem_request_hook;
	shmem_request_hook = xg_shmem_request;
	prev_shmem_startup_hook = shmem_startup_hook;
	shmem_startup_hook = xg_shmem_startup;
	RegisterXactCallback(xg_xact_callback, NULL);
	RegisterSubXactCallback(xg_subxact_callback, NULL);
}

/* Installed last, so that this hook sees a statement before the hooks of the extension that send it to the nodes. */
void
kingres_shard_xg_install_hooks(void)
{
	prev_ProcessUtility = ProcessUtility_hook;
	ProcessUtility_hook = xg_ProcessUtility;
}
