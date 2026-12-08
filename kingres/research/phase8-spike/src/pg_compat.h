/*-------------------------------------------------------------------------
 *
 * pg_compat.h
 *	  The only place of the spike that knows which PostgreSQL major it is
 *	  built for (ADR 0023: one source for PostgreSQL 18 and 19).
 *
 * The spike found no difference in the APIs it uses (ExecutorStart_hook,
 * ExecutorRun_hook, ProcessUtility_hook, RegisterSnapshotOnOwner,
 * PushActiveSnapshot, SPI_execute) between 18 and 19, so this file only
 * names the module magic and records the check.
 *
 * Copyright (c) 2026, RooyeKhat Media Co
 * SPDX-License-Identifier: AGPL-3.0-only
 *
 *-------------------------------------------------------------------------
 */
#ifndef AV_SPIKE_PG_COMPAT_H
#define AV_SPIKE_PG_COMPAT_H

#define AV_MODULE_MAGIC() \
	PG_MODULE_MAGIC_EXT(.name = "av_spike", .version = "1.0")

#endif							/* AV_SPIKE_PG_COMPAT_H */
