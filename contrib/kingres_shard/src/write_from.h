/*-------------------------------------------------------------------------
 *
 * write_from.h
 *	  UPDATE ... FROM and DELETE ... USING of a distributed table that read other tables
 *	  (kingres 0.10; the read side of a write).
 *
 * The decision is made on the rewritten statement, by the origin on its own tree and by a
 * receiving group on the parse of the text it received: both run the same function
 * (kingres_shard_write_fragment_analyze), so that a statement the origin ships is never
 * refused by a group, and a text of another shape is never run.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/write_from.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_WRITE_FROM_H
#define KINGRES_SHARD_WRITE_FROM_H

#include "postgres.h"

#include "access/attnum.h"
#include "nodes/parsenodes.h"
#include "nodes/pg_list.h"

/* kingres_shard.enable_write_from: off gives the refusals of 0.9 */
extern PGDLLIMPORT bool kingres_shard_enable_write_from;
/* kingres_shard.write_from_max_source_bytes (kB): the rows of the read side that the origin holds */
extern PGDLLIMPORT int kingres_shard_write_from_max_source_kb;

extern void kingres_shard_write_from_init(void);

/* The marker that starts the text of such a fragment: the placement it was decided with, the number of shipped sub-selects (0 or 1), routed (1) or sent whole to every group (0). */
#define KS_WRITE_JOIN_MARKER_PREFIX "/* kingres:write-join-fragment "
extern char *kingres_shard_write_marker(int64 place, int rp, int rt);
extern bool kingres_shard_parse_write_marker(const char *query_string, int64 *place, int *rp, int *rt);

/*
 * How the write is run.  rp = 0: every relation of the statement is the target, a table of its colocation group joined to it on the
 * distribution keys, or a reference table; every group runs the whole statement over its own buckets.  rp = 1: the other relations
 * are read by the origin as a SELECT of its own, and a sub-select over unnest() of array parameters stands for them in the text the
 * groups run; routed: each row goes to the group of the bucket of the expression that the statement equates with the distribution
 * column, else every group gets every row.
 */
typedef struct KsWriteFrom
{
	Oid			target_relid;
	Index		target_rti;
	int			colocation_id;
	AttrNumber	dist_attno;
	List	   *relids;			/* every table of the statement that the groups read or write, target included */
	int			rp;
	bool		routed;
	char	   *text;			/* the statement as the groups run it, without the marker */
	char	   *source_sql;		/* rp = 1: the SELECT that the origin runs: the shipped columns, then the route expression */
	int			ncols;			/* rp = 1: arrays shipped */
	int			first_param;	/* rp = 1: the number of the first array parameter */
} KsWriteFrom;

/*
 * The origin: can this UPDATE or DELETE of a distributed table be run on the groups?  True with *w filled (the text is already
 * decided once more on its parse, as a group decides it).  False with *why (a static or palloc'd string) when it cannot.
 */
extern bool kingres_shard_write_from_build(Query *parse, KsWriteFrom *w, const char **why);

/* A group: the decision on the parse of the text it received (rp and rt from the marker). */
extern bool kingres_shard_write_fragment_analyze(Query *q, int rp, int rt, KsWriteFrom *w, const char **why);

#endif							/* KINGRES_SHARD_WRITE_FROM_H */
