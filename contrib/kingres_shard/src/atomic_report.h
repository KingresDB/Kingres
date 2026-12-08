/*-------------------------------------------------------------------------
 *
 * atomic_report.h
 *	  Atomic visibility of distributed transactions (phase 8, increment P8-2): the report of a group (design 4.2) as the reader sees it, its parsing, and
 *	  the validation of the reports of one round (design 4.3, step 3), which is a pure function of the reports.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/atomic_report.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_ATOMIC_REPORT_H
#define KINGRES_SHARD_ATOMIC_REPORT_H

#include "postgres.h"

#include "nodes/pg_list.h"

#define AV_MAX_PARTS 16

/* the columns of kingres.av_report(), in order */
#define AV_REPORT_NCOLS 19

/* a member row visible under the snapshot of the group, young enough to be in the window: the dtx_id, its participants (group ids) and its age */
typedef struct AvCand
{
	char	   *id;
	int			nparts;
	int			parts[AV_MAX_PARTS];
	int64		age_us;
} AvCand;

/* a prepared transaction that is invisible in the snapshot, or a member row that committed after it (the gap): the dtx_id and its participants */
typedef struct AvPend
{
	char	   *id;
	int			nparts;
	int			parts[AV_MAX_PARTS];
} AvPend;

typedef struct AvReport
{
	int			group;
	int64		mono_now;
	int64		boot_id;
	bool		ready;			/* under the snapshot */
	bool		ready_now;		/* with the latest snapshot at the call (F3) */
	int64		ready_age_ms;
	bool		cluster_ready;
	bool		young;
	bool		clock_anomaly;
	bool		recording;
	char		settings_hash[48];
	char		expected_hash[48];
	char		window_action[16];	/* the dtx_window_action of the node: a covered statement needs rollback everywhere (C1) */
	int			ncands;
	AvCand	   *cands;
	int			npend;
	AvPend	   *pend;
	int			ninc;			/* the dtx_id of the transactions in kingres.dtx_incident: ignored by the validation */
	char	  **inc;
} AvReport;

/* a violation: the transaction is visible at some group of the statement and not (yet) visible at this one */
typedef struct AvViolation
{
	const char *id;
	int			group;
} AvViolation;

/* an open question of the pending rule: is this transaction visible at this group under its snapshot (the lookup of design 4.3, step 3)? */
typedef struct AvUnresolved
{
	const char *id;
	int			group;			/* the group to ask (g1) */
	int			pending_at;		/* the group where the transaction is pending (g2): a violation (id, pending_at) if the lookup finds it */
} AvUnresolved;

/* values: AV_REPORT_NCOLS texts as libpq or SPI give them (NULL for an SQL null).  Allocated in the current memory context. */
extern void kingres_shard_av_parse_report(const char *const *values, AvReport *r);

/*
 * The rules of design 4.3 step 3 over the reports of ONE round.  groups: the groups of the statement (the reports' groups).  Appends to *violations
 * (AvViolation *) and *unresolved (AvUnresolved *); returns the number of violations found without a lookup.  A transaction listed as an incident at any
 * group is ignored.  wt_us is Wt: a seed is a row not older than Wt / 2.
 */
extern int	kingres_shard_av_validate(AvReport **reps, int nreps, int64 wt_us, List **violations, List **unresolved);

/* The evidence checks of design 4.3 step 2: NULL when every report is good, else the reason (a static text) and the group that is not. */
extern const char *kingres_shard_av_evidence(AvReport **reps, int nreps, int slop_ms, int *bad_group, bool *only_young);

#endif							/* KINGRES_SHARD_ATOMIC_REPORT_H */
