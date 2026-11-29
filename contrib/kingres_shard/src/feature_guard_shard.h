/*-------------------------------------------------------------------------
 *
 * feature_guard_shard.h
 *	  The check of the feature locks of phase 15 at the settings that turn a
 *	  feature on (kingres_shard.count_distinct_mode, kingres_shard.shippable_extensions).
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/feature_guard_shard.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_FEATURE_GUARD_SHARD_H
#define KINGRES_SHARD_FEATURE_GUARD_SHARD_H

#include "postgres.h"

#include "utils/guc.h"

/*
 * KE007 when the feature is locked in this database by an extension.  Only a SET of a session in a transaction of a database is checked: the
 * value of a configuration file, of ALTER DATABASE ... SET or of a connection option is applied before there is a database to ask.
 */
extern void kingres_shard_feature_guard_on_set(const char *feature, GucSource source);

#endif							/* KINGRES_SHARD_FEATURE_GUARD_SHARD_H */
