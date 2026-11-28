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
 *	  table is not there: a server without kingres_shard has no lock.
 *
 *	  The table is read directly, with no SQL function and no schema privilege,
 *	  so that the check can run inside a table access method callback and for
 *	  a role that cannot use the schema.  It does not take the shared feature
 *	  lock of kingres_shard (that lock belongs to the entry points of
 *	  kingres_shard), so an action that starts while an extension is being
 *	  switched on may see the state before the switch.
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
	if (RelationGetDescr(rel)->natts < KFG_ATT_REASON)
	{
		table_close(rel, AccessShareLock);
		return false;
	}
	/* the latest committed state, as a lock needs it (a REPEATABLE READ transaction keeps its own); registered, as a scan needs */
	snap = GetTransactionSnapshot();
	if (!IsolationUsesXactSnapshot())
		snap = GetLatestSnapshot();
	snap = RegisterSnapshot(snap);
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

/* The guard of an entry point: KE007 when an extension locks the feature. */
static inline void
kingres_feature_guard(const char *feature)
{
	char	   *by = NULL;
	char	   *reason = NULL;

	if (kingres_feature_locked_by(feature, &by, &reason))
		ereport(ERROR,
				(errcode(KINGRES_FEATURE_SQLSTATE),
				 errmsg("feature %s is locked in this database by extension %s", feature, by),
				 reason ? errdetail_internal("%s", reason) : 0,
				 errhint("Switch %s off first (kingres.switch_extension_off('%s')).", by, by)));
}

#endif							/* KINGRES_FEATURE_GUARD_H */
