/*-------------------------------------------------------------------------
 *
 * atomic_vis.h
 *	  Atomic visibility of distributed transactions, increment P8-1 part 1:
 *	  the settings and the clock of the interface that kingresd calls.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/atomic_vis.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_ATOMIC_VIS_H
#define KINGRES_SHARD_ATOMIC_VIS_H

#include "kingres_shard.h"

/* the values of kingres_shard.atomic_visibility (design 4.1, seams document 2.4) */
typedef enum KsAvMode
{
	KS_AV_OFF = 0,
	KS_AV_RECORD,
	KS_AV_OBSERVE,
	KS_AV_ENFORCE
} KsAvMode;

/* the values of kingres_shard.dtx_window_action */
typedef enum KsAvWindowAction
{
	KS_AV_ACTION_COUNT = 0,
	KS_AV_ACTION_ROLLBACK
} KsAvWindowAction;

/* the values of kingres_shard.atomic_visibility_scope */
typedef enum KsAvScope
{
	KS_AV_SCOPE_AUTOCOMMIT = 0,
	KS_AV_SCOPE_STATEMENTS
} KsAvScope;

extern int	kingres_shard_av_mode;
extern int	kingres_shard_av_scope;
extern bool kingres_shard_av_kill;
extern int	kingres_shard_dtx_window;	/* ms */
extern int	kingres_shard_av_slop;	/* ms */
extern int	kingres_shard_av_wait_timeout;	/* ms */
extern int	kingres_shard_av_max_rounds;
extern int	kingres_shard_av_young_wait;	/* ms */
extern int	kingres_shard_dtx_window_action;
extern int	kingres_shard_dtx_member_retention; /* ms */
extern int	kingres_shard_dtx_member_max_rows;
extern int	kingres_shard_av_max_parts;

/* Defines the settings and takes the boot id; called from _PG_init (the postmaster). */
extern void kingres_shard_av_init(void);

/* CLOCK_BOOTTIME in microseconds (CLOCK_MONOTONIC where the system has no boot time clock). */
extern int64 kingres_shard_mono_us(void);

#endif							/* KINGRES_SHARD_ATOMIC_VIS_H */
