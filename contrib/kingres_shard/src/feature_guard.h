/*-------------------------------------------------------------------------
 *
 * feature_guard.h
 *	  The check of the feature locks of phase 15 (design/extension-
 *	  management-phase15.md, "Feature sets and mutual locks") for an extension
 *	  of KingresDB that has entry points of a feature that a third-party
 *	  extension can lock in a database.
 *
 *	  kingres_feature_guard(feature) raises KE007 when kingres.extension_registry
 *	  of this database has a managed extension that locks the feature (the same
 *	  answer as kingres.feature_locked(feature)), and does nothing when the
 *	  table is not there, or is not the table that kingres_shard made (see
 *	  kingres_feature_registry_ok): a server without kingres_shard has no lock.
 *
 *	  The table is read directly, with no SQL function and no schema privilege,
 *	  so that the check can run inside a table access method callback and for
 *	  a role that cannot use the schema.  The guard of an entry point takes the shared
 *	  feature lock of kingres_shard (kingres_feature_share_lock) first, so an
 *	  action that starts while an extension is being switched on waits for it
 *	  and sees the lock, and a switch-on counts what the action makes.
 *
 *	  This file is the same in kingres_columnar, kingres_ledger, kingres_sketch
 *	  and kingres_shard (src/feature_guard.h of each); change all four.
 *
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 * SPDX-License-Identifier: AGPL-3.0-only
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_FEATURE_GUARD_H
#define KINGRES_FEATURE_GUARD_H

#include "access/genam.h"
#include "access/xact.h"
#include "access/xlog.h"
#include "catalog/pg_class.h"
#include "catalog/pg_extension.h"
#include "catalog/pg_namespace.h"
#include "commands/extension.h"
#include "miscadmin.h"
#include "storage/lmgr.h"
#include "storage/proc.h"
#include "utils/acl.h"
#include "utils/syscache.h"
#include "access/htup_details.h"
#include "access/table.h"
#include "catalog/namespace.h"
#include "catalog/pg_type_d.h"
#include "utils/array.h"
#include "utils/builtins.h"
#include "utils/lsyscache.h"
#include "utils/rel.h"
#include "utils/snapmgr.h"

#define KINGRES_FEATURE_SQLSTATE MAKE_SQLSTATE('K', 'E', '0', '0', '7')

/* columns of kingres.extension_registry (0.10): name, version, schema_name, state, locks, lock_reason, ... */
#define KFG_ATT_NAME 1
#define KFG_ATT_STATE 4
#define KFG_ATT_LOCKS 5
#define KFG_ATT_REASON 6

/*
 * Is this the registry that kingres_shard made?  The schema and the table are found by name, and a role that can create objects in a database that has no
 * schema kingres could plant a table of that name (or a view, or a sequence) with other column types, and every datum read from it would be misread: a crash
 * of the backend, or locks that nobody switched on.  So the schema and the table must belong to a superuser, the table must be an ordinary table, and the
 * columns that are read must have the types of kingres.extension_registry.  Anything else is treated as no registry at all: never a lock, never a crash.
 */
static inline bool
kingres_feature_registry_ok(Relation rel, Oid nsp)
{
	Form_pg_class c = rel->rd_rel;
	TupleDesc	td = RelationGetDescr(rel);
	HeapTuple	ntup;
	bool		nsp_super;

	if (c->relkind != RELKIND_RELATION || !superuser_arg(c->relowner))
		return false;
	ntup = SearchSysCache1(NAMESPACEOID, ObjectIdGetDatum(nsp));
	if (!HeapTupleIsValid(ntup))
		return false;
	nsp_super = superuser_arg(((Form_pg_namespace) GETSTRUCT(ntup))->nspowner);
	ReleaseSysCache(ntup);
	if (!nsp_super || td->natts < KFG_ATT_REASON)
		return false;
	return !TupleDescAttr(td, KFG_ATT_NAME - 1)->attisdropped && TupleDescAttr(td, KFG_ATT_NAME - 1)->atttypid == NAMEOID &&
		!TupleDescAttr(td, KFG_ATT_STATE - 1)->attisdropped && TupleDescAttr(td, KFG_ATT_STATE - 1)->atttypid == TEXTOID &&
		!TupleDescAttr(td, KFG_ATT_LOCKS - 1)->attisdropped && TupleDescAttr(td, KFG_ATT_LOCKS - 1)->atttypid == TEXTARRAYOID &&
		!TupleDescAttr(td, KFG_ATT_REASON - 1)->attisdropped && TupleDescAttr(td, KFG_ATT_REASON - 1)->atttypid == TEXTOID;
}

/* Does an extension lock the feature?  The name of the first one (by name) and its reason, or false.  Raises nothing. */
static inline bool
kingres_feature_locked_by(const char *feature, char **by_out, char **reason_out)
{
	Oid			nsp = get_namespace_oid("kingres", true);
	Oid			relid;
	Relation	rel;
	SysScanDesc scan;
	HeapTuple	tup;
	char	   *by = NULL;
	char	   *reason = NULL;
	Snapshot	snap;

	if (!OidIsValid(nsp) || !IsTransactionState())
		return false;
	relid = get_relname_relid("extension_registry", nsp);
	if (!OidIsValid(relid))
		return false;
	rel = table_open(relid, AccessShareLock);
	if (!kingres_feature_registry_ok(rel, nsp))
	{
		table_close(rel, AccessShareLock);
		return false;
	}
	/* the latest committed state, as a lock needs it (also in a REPEATABLE READ transaction: this is a catalogue of KingresDB, not data of the user); registered, as a scan needs */
	(void) GetTransactionSnapshot();
	snap = RegisterSnapshot(GetLatestSnapshot());
	scan = systable_beginscan(rel, InvalidOid, false, snap, 0, NULL);
	while ((tup = systable_getnext(scan)) != NULL)
	{
		bool		isnull;
		Datum		d;
		char	   *state;
		ArrayType  *arr;
		Datum	   *elems;
		int			n;
		int			i;
		bool		hit = false;
		const char *name;

		d = heap_getattr(tup, KFG_ATT_STATE, RelationGetDescr(rel), &isnull);
		if (isnull)
			continue;
		state = TextDatumGetCString(d);
		if (strcmp(state, "managed") != 0)
			continue;
		d = heap_getattr(tup, KFG_ATT_LOCKS, RelationGetDescr(rel), &isnull);
		if (isnull)
			continue;
		arr = DatumGetArrayTypeP(d);
		deconstruct_array(arr, TEXTOID, -1, false, TYPALIGN_INT, &elems, NULL, &n);
		for (i = 0; i < n && !hit; i++)
			hit = strcmp(TextDatumGetCString(elems[i]), feature) == 0;
		if (!hit)
			continue;
		d = heap_getattr(tup, KFG_ATT_NAME, RelationGetDescr(rel), &isnull);
		name = NameStr(*DatumGetName(d));
		/* the first by name, as kingres.feature_locked() answers */
		if (by == NULL || strcmp(name, by) < 0)
		{
			by = pstrdup(name);
			d = heap_getattr(tup, KFG_ATT_REASON, RelationGetDescr(rel), &isnull);
			reason = isnull ? NULL : TextDatumGetCString(d);
		}
	}
	systable_endscan(scan);
	UnregisterSnapshot(snap);
	table_close(rel, AccessShareLock);
	if (by == NULL)
		return false;
	*by_out = by;
	*reason_out = reason;
	return true;
}

/*
 * The shared side of the feature lock of kingres_shard (a lock on the extension object of kingres_shard, subid 1, the lock that kingres_internal_feature_lock
 * takes), held to the end of the transaction: the switch-on of an extension takes it exclusively before it counts what a feature has in use, so a
 * relation that this transaction makes cannot slip in between the count and the lock (KE006 holds).  The wait is bounded (30 s, or a smaller lock_timeout of
 * the session).  A database without kingres_shard has no such lock.
 */
static inline void
kingres_feature_share_lock(void)
{
	Oid			ext;
	int			saved = LockTimeout;

	/* a server in recovery refuses this lock mode, and a standby switches no feature on: nothing to order against */
	if (!IsTransactionState() || RecoveryInProgress())
		return;
	ext = get_extension_oid("kingres_shard", true);
	if (!OidIsValid(ext))
		return;
	if (LockTimeout <= 0 || LockTimeout > 30000)
		LockTimeout = 30000;
	PG_TRY();
	{
		LockDatabaseObject(ExtensionRelationId, ext, 1, ShareLock);
	}
	PG_FINALLY();
	{
		LockTimeout = saved;
	}
	PG_END_TRY();
}

/* The guard of an entry point: KE007 when an extension locks the feature. */
static inline void
kingres_feature_guard(const char *feature)
{
	char	   *by = NULL;
	char	   *reason = NULL;

	kingres_feature_share_lock();
	if (kingres_feature_locked_by(feature, &by, &reason))
		ereport(ERROR,
				(errcode(KINGRES_FEATURE_SQLSTATE),
				 errmsg("feature %s is locked in this database by extension %s", feature, by),
				 reason ? errdetail_internal("%s", reason) : 0,
				 errhint("Switch %s off first (kingres.switch_extension_off('%s')).", by, by)));
}

#endif							/* KINGRES_FEATURE_GUARD_H */
