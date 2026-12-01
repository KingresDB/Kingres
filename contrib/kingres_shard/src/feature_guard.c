/*-------------------------------------------------------------------------
 *
 * feature_guard.c
 *	  The check of the feature locks of phase 15 at the settings that turn a
 *	  feature on (see feature_guard.h and feature_guard_shard.h).
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/feature_guard.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/xact.h"
#include "miscadmin.h"

#include "feature_guard.h"
#include "feature_guard_shard.h"

void
kingres_shard_feature_guard_on_set(const char *feature, GucSource source)
{
	if (source != PGC_S_SESSION || !IsTransactionState() || !OidIsValid(MyDatabaseId))
		return;
	kingres_feature_guard(feature);
}
