/*-------------------------------------------------------------------------
 *
 * atomic_report.c
 *	  Atomic visibility of distributed transactions (phase 8, increment P8-2): the report of a group and the validation of the reports of one round.
 *
 * The report itself is the SQL function kingres.av_report() (the script of the extension): it runs inside the snapshot of the reader (a helper session in
 * REPEATABLE READ, or SPI under the candidate snapshot at the local group) and answers one row.  What a function of the SQL cannot do, reading with the
 * LATEST snapshot while a transaction snapshot is in force, is done by the two C functions here: kingres.internal_av_latest() (the member rows that
 * committed after the snapshot and the readiness at the call, design 4.2 and F3) and kingres.internal_xid8() (a prepared transaction's id as a full id, so
 * that pg_visible_in_snapshot can be asked, F4).
 *
 * The validation (kingres_shard_av_validate) is the rule of design 4.3 step 3 and a pure function of the reports of ONE round: seeds (a row young enough
 * to be a seed at one group and not in the report of another participant), pending (a prepared transaction, or a gap row, invisible in the snapshot of one
 * group and in the report of another) and the unresolved lookups that the caller answers with one more question to the group.  The argument of design 4.6
 * is about exactly this function and the span bound of the caller.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/atomic_report.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/transam.h"
#include "access/xact.h"
#include "catalog/pg_type.h"
#include "executor/spi.h"
#include "fmgr.h"
#include "miscadmin.h"
#include "utils/builtins.h"
#include "utils/jsonb.h"
#include "utils/numeric.h"
#include "utils/snapmgr.h"
#include "utils/xid8.h"

#include "atomic_report.h"
#include "atomic_vis.h"
#include "forward_auth.h"

PG_FUNCTION_INFO_V1(kingres_internal_xid8);
PG_FUNCTION_INFO_V1(kingres_internal_av_latest);

/* ------------------------------------------------------------------------
 * Parsing
 * ---------------------------------------------------------------------- */

/* "{a,b,c}" into strings (the elements are digits, letters, underscores and dots: no quoting is ever needed); NULL and "{}" are none */
static char **
split_array(const char *text, int *n)
{
	char	   *copy;
	char	   *p;
	char	  **out;
	int			cap = 8;
	int			len;

	*n = 0;
	if (text == NULL)
		return NULL;
	len = strlen(text);
	if (len < 2 || text[0] != '{' || text[len - 1] != '}')
		elog(ERROR, "the report of atomic visibility has a column that is not an array: \"%s\"", text);
	if (len == 2)
		return NULL;
	copy = pnstrdup(text + 1, len - 2);
	out = palloc(sizeof(char *) * cap);
	for (p = copy;;)
	{
		char	   *comma = strchr(p, ',');

		if (comma != NULL)
			*comma = '\0';
		if (*n >= cap)
		{
			cap *= 2;
			out = repalloc(out, sizeof(char *) * cap);
		}
		out[(*n)++] = p;
		if (comma == NULL)
			break;
		p = comma + 1;
	}
	return out;
}

/* "0.1.2" into group ids */
static int
parse_parts(const char *text, int *parts)
{
	int			n = 0;
	const char *p = text;

	while (*p != '\0' && n < AV_MAX_PARTS)
	{
		char	   *end;
		long		v = strtol(p, &end, 10);

		if (end == p)
			break;
		parts[n++] = (int) v;
		p = (*end == '.') ? end + 1 : end;
		if (*end != '.')
			break;
	}
	return n;
}

static bool
text_bool(const char *v)
{
	return v != NULL && v[0] == 't';
}

static int64
text_int64(const char *v)
{
	return v == NULL ? 0 : pg_strtoint64(v);
}

static int
cand_cmp(const void *a, const void *b)
{
	return strcmp(((const AvCand *) a)->id, ((const AvCand *) b)->id);
}

static int
str_cmp(const void *a, const void *b)
{
	return strcmp(*(char *const *) a, *(char *const *) b);
}

void
kingres_shard_av_parse_report(const char *const *v, AvReport *r)
{
	int			n_ids;
	int			n_parts;
	int			n_ages;
	char	  **ids = split_array(v[12], &n_ids);
	char	  **parts = split_array(v[13], &n_parts);
	char	  **ages = split_array(v[14], &n_ages);
	int			i;

	memset(r, 0, sizeof(AvReport));
	r->group = (int) text_int64(v[0]);
	r->mono_now = text_int64(v[1]);
	r->boot_id = text_int64(v[2]);
	r->ready = text_bool(v[3]);
	r->ready_now = text_bool(v[4]);
	r->ready_age_ms = text_int64(v[5]);
	r->cluster_ready = text_bool(v[6]);
	strlcpy(r->settings_hash, v[7] == NULL ? "" : v[7], sizeof(r->settings_hash));
	strlcpy(r->expected_hash, v[8] == NULL ? "" : v[8], sizeof(r->expected_hash));
	r->young = text_bool(v[9]);
	r->clock_anomaly = text_bool(v[10]);
	r->recording = text_bool(v[11]);
	if (n_ids != n_parts || n_ids != n_ages)
		elog(ERROR, "the candidate arrays of the report of atomic visibility differ in length (%d, %d, %d)", n_ids, n_parts, n_ages);
	r->ncands = n_ids;
	r->cands = palloc0(sizeof(AvCand) * Max(n_ids, 1));
	for (i = 0; i < n_ids; i++)
	{
		r->cands[i].id = ids[i];
		r->cands[i].nparts = parse_parts(parts[i], r->cands[i].parts);
		r->cands[i].age_us = pg_strtoint64(ages[i]);
	}
	ids = split_array(v[15], &n_ids);
	parts = split_array(v[16], &n_parts);
	if (n_ids != n_parts)
		elog(ERROR, "the pending arrays of the report of atomic visibility differ in length (%d, %d)", n_ids, n_parts);
	r->npend = n_ids;
	r->pend = palloc0(sizeof(AvPend) * Max(n_ids, 1));
	for (i = 0; i < n_ids; i++)
	{
		r->pend[i].id = ids[i];
		r->pend[i].nparts = parse_parts(parts[i], r->pend[i].parts);
	}
	r->inc = split_array(v[17], &r->ninc);
	strlcpy(r->window_action, v[18] == NULL ? "" : v[18], sizeof(r->window_action));
	/* sorted, so that the validation looks a row up in log time (M3) */
	if (r->ncands > 1)
		qsort(r->cands, r->ncands, sizeof(AvCand), cand_cmp);
	if (r->ninc > 1)
		qsort(r->inc, r->ninc, sizeof(char *), str_cmp);
}

/* ------------------------------------------------------------------------
 * The evidence checks and the validation
 * ---------------------------------------------------------------------- */

const char *
kingres_shard_av_evidence(AvReport **reps, int nreps, int slop_ms, int *bad_group, bool *only_young)
{
	const char *young_group_reason = NULL;
	int			i;

	*only_young = false;
	*bad_group = -1;
	for (i = 0; i < nreps; i++)
	{
		AvReport   *r = reps[i];
		const char *why = NULL;

		if (!r->ready || !r->ready_now)
			why = "its evidence is not ready (a recording gap)";
		else if (r->ready_age_ms <= slop_ms)
			why = "its evidence has not been ready for longer than kingres_shard.av_slop";
		else if (!r->cluster_ready)
			why = "the cluster is not ready";
		else if (r->expected_hash[0] == '\0' || strcmp(r->settings_hash, r->expected_hash) != 0)
			why = "its settings are not the ones the cluster expects";
		else if (r->clock_anomaly)
			why = "its clock jumped";
		else if (!r->recording)
			why = "it does not record";
		else if (strcmp(r->window_action, "rollback") != 0)
			why = "its dtx_window_action is not rollback, so its transactions are not bounded";
		if (why != NULL)
		{
			*bad_group = r->group;
			return why;
		}
		if (r->young && young_group_reason == NULL)
		{
			young_group_reason = "it has just started, been promoted or had a clock jump";
			*bad_group = r->group;
		}
	}
	if (young_group_reason != NULL)
		*only_young = true;
	return young_group_reason;
}

static AvReport *
find_rep(AvReport **reps, int nreps, int group)
{
	int			i;

	for (i = 0; i < nreps; i++)
		if (reps[i]->group == group)
			return reps[i];
	return NULL;
}

static bool
has_cand(const AvReport *r, const char *id)
{
	AvCand		key;

	if (r->ncands == 0)
		return false;
	key.id = (char *) id;
	return bsearch(&key, r->cands, r->ncands, sizeof(AvCand), cand_cmp) != NULL;
}

static bool
is_incident(AvReport **reps, int nreps, const char *id)
{
	int			i;

	for (i = 0; i < nreps; i++)
		if (reps[i]->ninc > 0 && bsearch(&id, reps[i]->inc, reps[i]->ninc, sizeof(char *), str_cmp) != NULL)
			return true;
	return false;
}

/* the origin group that the name of a transaction carries: kingres_h<group>_... */
static int
id_origin_group(const char *id)
{
	return (strncmp(id, "kingres_h", 9) == 0) ? atoi(id + 9) : -1;
}

int
kingres_shard_av_validate(AvReport **reps, int nreps, int64 wt_us, List **violations, List **unresolved)
{
	int			found = 0;
	int			i;
	int			j;
	int			k;

	/* Seeds: a row young enough that every participant has one in the same window; a participant of the statement that has none is a violation. */
	for (i = 0; i < nreps; i++)
	{
		AvReport   *r1 = reps[i];

		for (j = 0; j < r1->ncands; j++)
		{
			AvCand	   *c = &r1->cands[j];

			/*
			 * A seed is a row not older than Wt / 2.  A row at a PARTICIPANT whose transaction names an origin group that is in the statement, and that has no row
			 * of it there, is judged by the whole window: the participant's row is the OLD end of the transaction (written at its PREPARE), and when the origin
			 * stalled after its last check, or recovery committed the participant, it is the participant that shows the commit first and the origin that does not
			 * show it yet (H1, M-A).
			 */
			{
				int			og = id_origin_group(c->id);
				AvReport   *ro = (og != r1->group) ? find_rep(reps, nreps, og) : NULL;
				int64		bound = (ro != NULL && !has_cand(ro, c->id)) ? wt_us : wt_us / 2;

				if (c->age_us > bound)
					continue;
			}
			if (is_incident(reps, nreps, c->id))
				continue;
			for (k = 0; k < c->nparts; k++)
			{
				AvReport   *r2;

				if (c->parts[k] == r1->group)
					continue;
				r2 = find_rep(reps, nreps, c->parts[k]);
				if (r2 == NULL || has_cand(r2, c->id))
					continue;
				{
					AvViolation *v = palloc(sizeof(AvViolation));

					v->id = c->id;
					v->group = r2->group;
					*violations = lappend(*violations, v);
					found++;
				}
			}
		}
	}
	/* Pending: invisible here (a prepared transaction, or a row that committed after the snapshot); visible at a participant, or not known there. */
	for (i = 0; i < nreps; i++)
	{
		AvReport   *r2 = reps[i];

		for (j = 0; j < r2->npend; j++)
		{
			AvPend	   *p = &r2->pend[j];

			if (is_incident(reps, nreps, p->id))
				continue;
			for (k = 0; k < p->nparts; k++)
			{
				AvReport   *r1;

				if (p->parts[k] == r2->group)
					continue;
				r1 = find_rep(reps, nreps, p->parts[k]);
				if (r1 == NULL)
					continue;
				if (has_cand(r1, p->id))
				{
					AvViolation *v = palloc(sizeof(AvViolation));

					v->id = p->id;
					v->group = r2->group;
					*violations = lappend(*violations, v);
					found++;
				}
				else
				{
					AvUnresolved *u = palloc(sizeof(AvUnresolved));

					u->id = p->id;
					u->group = r1->group;
					u->pending_at = r2->group;
					*unresolved = lappend(*unresolved, u);
				}
			}
		}
	}
	return found;
}

/* ------------------------------------------------------------------------
 * SQL functions
 * ---------------------------------------------------------------------- */

/* kingres.internal_xid8(xid): the full id of a transaction id that is within two billion of the next one. */
Datum
kingres_internal_xid8(PG_FUNCTION_ARGS)
{
	TransactionId xid = PG_GETARG_TRANSACTIONID(0);

	PG_RETURN_FULLTRANSACTIONID(FullTransactionIdFromAllowableAt(ReadNextFullTransactionId(), xid));
}

/*
 * kingres.internal_av_latest(xmin xid8, group int) returns jsonb
 *
 * Read with the LATEST snapshot, whatever snapshot the caller is in (design 4.2, F3 and the gap): {"ready_now": <av_state.ready of the group>, "members":
 * [{"id": dtx_id, "parts": "0.1.2", "xid": "<xid8>"}]} for the member rows whose xid is at or above xmin (a row that committed before the snapshot's xmin is
 * visible in the snapshot, so only these can be a gap).  The caller takes the ones that its own snapshot does not see.
 */
Datum
kingres_internal_av_latest(PG_FUNCTION_ARGS)
{
	Datum		args[2];
	Oid			types[2] = {XID8OID, INT4OID};
	char	   *text = NULL;
	MemoryContext outer = CurrentMemoryContext;
	Datum		result;

	if (!kingres_shard_av_session_ok())
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied for function internal_av_latest")));
	args[0] = PG_GETARG_DATUM(0);
	args[1] = PG_GETARG_DATUM(1);
	PushActiveSnapshot(GetLatestSnapshot());
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	if (SPI_execute_with_args("SELECT pg_catalog.jsonb_build_object("
							  "'ready_now', COALESCE((SELECT s.ready FROM kingres.av_state s WHERE s.group_id OPERATOR(pg_catalog.=) $2), false), "
							  "'members', COALESCE((SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object('id', m.dtx_id, "
							  "'parts', pg_catalog.array_to_string(m.parts, '.'), 'xid', m.xid::pg_catalog.text)) "
							  "FROM kingres.dtx_member m WHERE m.xid OPERATOR(pg_catalog.>=) $1), '[]'::pg_catalog.jsonb))::pg_catalog.text",
							  2, types, args, NULL, true, 0) != SPI_OK_SELECT || SPI_processed != 1)
		elog(ERROR, "could not read the latest evidence of atomic visibility");
	{
		char	   *s = SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1);
		MemoryContext old = MemoryContextSwitchTo(outer);

		text = pstrdup(s);
		MemoryContextSwitchTo(old);
	}
	SPI_finish();
	PopActiveSnapshot();
	result = DirectFunctionCall1(jsonb_in, CStringGetDatum(text));
	PG_RETURN_DATUM(result);
}

/*
 * kingres.internal_av_validate(reports jsonb, wt_us bigint) returns text
 *
 * The evidence checks and the validation of design 4.3 as a function of reports given as data, for the tests: a JSON array of objects with the columns of
 * kingres.av_report() as keys (strings, numbers or booleans; arrays in their text form "{a,b}").  Answers "evidence: <reason> (group n)" when a check fails, else the
 * violations "V:<id>@<group>" and the questions "U:<id>@<group>" (the unresolved lookups, asked of the group) separated by semicolons; "ok" for neither.
 */
PG_FUNCTION_INFO_V1(kingres_internal_av_validate);

static const char *const av_col_names[AV_REPORT_NCOLS] = {
	"group_id", "mono_now", "boot_id", "ready", "ready_now", "ready_age_ms", "cluster_ready", "settings_hash", "expected_hash", "young",
	"clock_anomaly", "recording", "cand_ids", "cand_parts", "cand_ages", "pend_ids", "pend_parts", "inc_ids", "window_action"
};

Datum
kingres_internal_av_validate(PG_FUNCTION_ARGS)
{
	Jsonb	   *jb = PG_GETARG_JSONB_P(0);
	int64		wt = PG_GETARG_INT64(1);
	JsonbIterator *it;
	JsonbValue	v;
	JsonbIteratorToken tok;
	AvReport  **reps = palloc(sizeof(AvReport *) * 64);
	int			nreps = 0;
	List	   *violations = NIL;
	List	   *unresolved = NIL;
	StringInfoData out;
	ListCell   *lc;
	int			bad_group;
	bool		only_young;
	const char *why;

	if (!superuser())
		ereport(ERROR, (errcode(ERRCODE_INSUFFICIENT_PRIVILEGE), errmsg("permission denied for function internal_av_validate")));
	it = JsonbIteratorInit(&jb->root);
	while ((tok = JsonbIteratorNext(&it, &v, true)) != WJB_DONE)
	{
		const char *vals[AV_REPORT_NCOLS];
		int			i;

		if (tok != WJB_ELEM || v.type != jbvBinary)
			continue;
		if (nreps >= 64)
			elog(ERROR, "at most 64 reports");
		for (i = 0; i < AV_REPORT_NCOLS; i++)
		{
			JsonbValue	key;
			JsonbValue *kv;

			key.type = jbvString;
			key.val.string.val = (char *) av_col_names[i];
			key.val.string.len = strlen(av_col_names[i]);
			kv = findJsonbValueFromContainer(v.val.binary.data, JB_FOBJECT, &key);

			vals[i] = NULL;
			if (kv == NULL)
				continue;
			if (kv->type == jbvString)
				vals[i] = pnstrdup(kv->val.string.val, kv->val.string.len);
			else if (kv->type == jbvNumeric)
				vals[i] = DatumGetCString(DirectFunctionCall1(numeric_out, NumericGetDatum(kv->val.numeric)));
			else if (kv->type == jbvBool)
				vals[i] = kv->val.boolean ? "t" : "f";
		}
		reps[nreps] = palloc(sizeof(AvReport));
		kingres_shard_av_parse_report(vals, reps[nreps]);
		nreps++;
	}
	initStringInfo(&out);
	why = kingres_shard_av_evidence(reps, nreps, kingres_shard_av_slop, &bad_group, &only_young);
	if (why != NULL)
	{
		appendStringInfo(&out, "evidence: %s (group %d)", why, bad_group);
		PG_RETURN_TEXT_P(cstring_to_text(out.data));
	}
	(void) kingres_shard_av_validate(reps, nreps, wt, &violations, &unresolved);
	foreach(lc, violations)
	{
		AvViolation *x = (AvViolation *) lfirst(lc);

		appendStringInfo(&out, "%sV:%s@%d", out.len > 0 ? ";" : "", x->id, x->group);
	}
	foreach(lc, unresolved)
	{
		AvUnresolved *x = (AvUnresolved *) lfirst(lc);

		appendStringInfo(&out, "%sU:%s@%d", out.len > 0 ? ";" : "", x->id, x->group);
	}
	PG_RETURN_TEXT_P(cstring_to_text(out.len > 0 ? out.data : "ok"));
}
