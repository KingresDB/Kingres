/*-------------------------------------------------------------------------
 *
 * atomic_vis.h
 *	  Atomic visibility of distributed transactions (phase 8): the settings,
 *	  the clock, the counters in shared memory, the watcher process and the
 *	  writer side of the evidence (the member rows).  The reader is in
 *	  atomic_read.h.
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

/* the most participants of a recorded transaction whatever kingres_shard.av_max_parts says (the setting's own maximum), and the characters a gid tag adds */
#define KS_AV_PARTS_HARD_MAX 16
#define KS_GID_TAG_CHARS 16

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
extern int	kingres_shard_av_max_report_rows;
extern int	kingres_shard_av_sightings;
extern bool kingres_shard_av_strict;
extern bool kingres_shard_av_avoid_repartition;

/* Defines the settings and takes the boot id; called from _PG_init (the postmaster). */
extern void kingres_shard_av_init(void);

/* CLOCK_BOOTTIME in microseconds (CLOCK_MONOTONIC where the system has no boot time clock). */
extern int64 kingres_shard_mono_us(void);

/* ------------------------------------------------------------------------
 * The counters (seams document 2.2) and the clock state, in shared memory
 * ---------------------------------------------------------------------- */
typedef enum KsAvCounter
{
	KS_AVC_VALID_OK = 0,		/* av_validations_total{result} */
	KS_AVC_VALID_RETAKEN,
	KS_AVC_VALID_FAILED,
	KS_AVC_NC_WRITTEN,			/* av_statements_not_covered_total{reason} */
	KS_AVC_NC_SINGLE,
	KS_AVC_NC_CURSOR,
	KS_AVC_NC_FUNCTION,
	KS_AVC_NC_REPART,
	KS_AVC_NC_ISOLATION,
	KS_AVC_NC_KILL,
	KS_AVC_ROUNDS_SUM,
	KS_AVC_ROUNDS_COUNT,
	KS_AVC_WAIT_US,
	KS_AVC_WAIT_COUNT,
	KS_AVC_ERR_UNAVAILABLE,		/* av_errors_total{sqlstate} */
	KS_AVC_ERR_EVIDENCE,
	KS_AVC_ERR_NOT_COVERED,
	KS_AVC_SHADOW_VIOLATIONS,
	KS_AVC_WINDOW_OVERRUN,
	KS_AVC_COMMIT_OVERRUN,		/* origin: more than dtx_window from the first PREPARE to its commit (dtx_commit_overrun_total) */
	KS_AVC_NCOUNTERS
} KsAvCounter;

extern void kingres_shard_av_bump(KsAvCounter c, uint64 n);
extern uint64 kingres_shard_av_counter(KsAvCounter c);

/* The watcher (design 4.2, the worker that watches the recovery state and the clocks); registered from _PG_init. */
extern void kingres_shard_av_register_watcher(void);

/* Seconds in the sense of the design: Wt = 2 * (dtx_window + av_slop), in microseconds. */
extern int64 kingres_shard_av_wt_us(void);

/* Is this node young (the instance started, was promoted, or had a clock jump less than Wt + dtx_window ago), and is its clock anomalous? */
extern bool kingres_shard_av_young(void);
extern bool kingres_shard_av_clock_anomaly(void);

/* ------------------------------------------------------------------------
 * The writer side (design 4.1)
 * ---------------------------------------------------------------------- */

/* Take the stored mode and scope of the database for a session opened before they changed (once in each transaction); see atomic_vis.c. */
extern void kingres_shard_av_refresh_mode(void);
extern void kingres_shard_av_note_utility(Node *parsetree);

/* Does the database of this session record member rows (mode record, observe or enforce)? */
extern bool kingres_shard_av_recording(void);

/*
 * The origin of a distributed transaction, at pre-commit and before any PREPARE: in observe and enforce the settings hash of this
 * node must equal the expected one of av_cluster, or the transaction is refused (design 4.1, N1).
 */
extern void kingres_shard_av_check_origin(void);

/* The member row of the origin, in the transaction that is committing, and the mark that something was prepared on this node. */
extern void kingres_shard_av_record_local(const char *dtx_id, const int *groups, int ngroups);

/* The origin measured the prepare phase of a transaction: counts an overrun and, with the action rollback, refuses the transaction. */
extern void kingres_shard_av_window_check(int64 started_us, int64 ended_us);

/* After the local commit of a recorded transaction, before COMMIT PREPARED: waits av_slop when the time since the first PREPARE went over dtx_window (H1). */
extern void kingres_shard_av_after_decision(int64 started_us);

/* Recovery: how long ago it first saw the decision of this gid as committed (ms, 0 the first time); it leaves the gid alone for av_slop (M-A). */
extern int64 kingres_shard_av_decision_age_ms(const char *gid);

/* The participant list as the component of a gid, "p1.2.3" (groups in ascending order), and as an array literal "{1,2,3}". */
extern char *kingres_shard_av_parts_component(const int *groups, int ngroups);
extern char *kingres_shard_av_parts_literal(const int *groups, int ngroups);

/* The settings hash of seams document 3 for the settings of this node (record on). */
extern void kingres_shard_av_settings_hash(bool record, char *out33);

/* The last time (kingres_shard_mono_us) a member row was written on this node, 0 when none since the start. */
extern int64 kingres_shard_av_last_prepare_mono(void);
extern int64 kingres_shard_av_boot_id(void);

/* May this session read the evidence (design 12.1)?  And the scope in which the reader of this backend calls its own functions. */
extern bool kingres_shard_av_session_ok(void);
extern void kingres_shard_av_reader_scope(bool on);

/* The enforce flag of the recovery launcher (recovery interval of one second while some database enforces). */
extern void kingres_shard_av_note_enforce(void);
extern bool kingres_shard_av_enforce_seen(bool clear);

#endif							/* KINGRES_SHARD_ATOMIC_VIS_H */
