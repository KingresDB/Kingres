/*-------------------------------------------------------------------------
 *
 * table_lock.c
 *	  kingres.lock_table_everywhere(relation regclass, wait_ms int): take
 *	  ACCESS EXCLUSIVE on a distributed or reference table on every node, in
 *	  the caller's transaction (phase 23, design/clone-snapshot-phase23.md,
 *	  section 15.3; the going back of a table is a reload under this lock).
 *
 * LOCK TABLE is local: the extension does not propagate it.  This function
 * takes the lock here and then on every other active primary, in node id
 * order (the order of the writes, of the extension's own table operations and
 * of a bucket move, so that no two of them wait for each other the other way
 * round).  Without ONLY the lock covers the table and its partitions on a
 * node, so a distributed table is locked on every node's parent and on the
 * bucket partitions that the node holds.
 *
 * The function never queues for a lock while holding another one.  Each node
 * is tried with LOCK TABLE ... NOWAIT (kingres.internal_try_lock_table(), in a
 * subtransaction, so a refusal leaves nothing taken on that node) for at most
 * wait_ms; when the time is over the function raises lock_not_available
 * ("lock_busy", naming the node and the holders) and the transaction ends
 * with it, which releases what was taken on the nodes before.  A writer that
 * holds a lock on the next node and waits for this call's lock on the one
 * before would be a distributed deadlock that PostgreSQL cannot see; a short
 * try and a release is what the README's "Waiting" section prescribes.
 *
 * A session that is lost after the lock must end the transaction, never lose
 * the lock silently: the remote session of every node is registered as a user
 * write (kingres_shard_begin_write_xact), so a lost session aborts the
 * transaction, and the participants commit with two-phase commit.
 *
 * The function runs as the caller (SECURITY INVOKER; the remote sessions are
 * opened for the same role), so the privilege is that of LOCK TABLE ... IN
 * ACCESS EXCLUSIVE MODE: UPDATE, DELETE or TRUNCATE on the table.  EXECUTE is
 * not granted to PUBLIC.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/table_lock.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/xact.h"
#include "catalog/pg_class.h"
#include "catalog/pg_type_d.h"
#include "executor/spi.h"
#include "fmgr.h"
#include "miscadmin.h"
#include "utils/builtins.h"
#include "utils/lsyscache.h"
#include "utils/timestamp.h"

#include "catalog.h"
#include "forward_auth.h"
#include "kingres_shard.h"
#include "node_conn.h"

PG_FUNCTION_INFO_V1(kingres_lock_table_everywhere);

#define LOCK_EVERYWHERE_MAX_WAIT_MS 600000

static int
compare_node_ids_for_lock(const ListCell *a, const ListCell *b)
{
	int			x = ((const KsNode *) lfirst(a))->node_id;
	int			y = ((const KsNode *) lfirst(b))->node_id;

	return (x > y) - (x < y);
}

/* The answer of kingres.internal_try_lock_table(): NULL is "locked", otherwise the holders of the table. */
static void
lock_busy(int node_id, const char *qualified, int wait_ms, const char *who)
{
	ereport(ERROR,
			(errcode(ERRCODE_LOCK_NOT_AVAILABLE),
			 errmsg("lock_busy: could not lock table %s on node %d within %d ms%s%s",
					qualified, node_id, wait_ms, (who != NULL && who[0] != '\0') ? ", held by " : "",
					(who != NULL) ? who : ""),
			 errhint("The locks taken on other nodes are released with the transaction; try again when the holders are done.")));
}

/* One try on this node.  Returns NULL when locked, else the holders as text (possibly empty). */
static char *
try_local(Oid relid)
{
	char	   *who = NULL;
	Oid			argtypes[1] = {REGCLASSOID};
	Datum		values[1];
	int			ret;

	values[0] = ObjectIdGetDatum(relid);
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	ret = SPI_execute_with_args("SELECT " KINGRES_SHARD_SCHEMA ".internal_try_lock_table($1)",
								1, argtypes, values, NULL, false, 1);
	if (ret != SPI_OK_SELECT || SPI_processed != 1)
		elog(ERROR, "could not try the table lock on this node");
	{
		bool		isnull;
		Datum		d = SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1, &isnull);

		if (!isnull)
		{
			char	   *s = TextDatumGetCString(d);

			SPI_finish();
			who = pstrdup(s);
			return who;
		}
	}
	SPI_finish();
	return NULL;
}

/* One try on a remote node, in its transaction.  Returns NULL when locked, else the holders. */
static char *
try_remote(KsConn *kc, const char *qualified)
{
	const char *params[1];
	PGresult   *res;
	char	   *who = NULL;

	params[0] = qualified;
	res = kingres_shard_exec_params(kc,
									 "SELECT " KINGRES_SHARD_SCHEMA ".internal_try_lock_table($1::pg_catalog.regclass)",
									 1, NULL, params, true);
	if (PQntuples(res) != 1)
	{
		PQclear(res);
		elog(ERROR, "could not try the table lock on a node");
	}
	if (!PQgetisnull(res, 0, 0))
		who = pstrdup(PQgetvalue(res, 0, 0));
	PQclear(res);
	return who;
}

Datum
kingres_lock_table_everywhere(PG_FUNCTION_ARGS)
{
	Oid			relid;
	int			wait_ms;
	char		relkind;
	char	   *qualified;
	const KsCatalog *cat;
	const KsDistTable *dt;
	List	   *nodes = NIL;
	ListCell   *lc;
	TimestampTz until;
	char	   *who;
	long		pause_us;

	if (PG_ARGISNULL(0))
		ereport(ERROR,
				(errcode(ERRCODE_NULL_VALUE_NOT_ALLOWED),
				 errmsg("kingres.lock_table_everywhere() needs a table")));
	relid = PG_GETARG_OID(0);
	wait_ms = PG_ARGISNULL(1) ? 200 : PG_GETARG_INT32(1);
	if (wait_ms < 0 || wait_ms > LOCK_EVERYWHERE_MAX_WAIT_MS)
		ereport(ERROR,
				(errcode(ERRCODE_INVALID_PARAMETER_VALUE),
				 errmsg("the wait of kingres.lock_table_everywhere() must be between 0 and %d ms", LOCK_EVERYWHERE_MAX_WAIT_MS)));
	if (RecoveryInProgress())
		ereport(ERROR,
				(errcode(ERRCODE_READ_ONLY_SQL_TRANSACTION),
				 errmsg("kingres.lock_table_everywhere() cannot run on a server in recovery")));
	if (!IsTransactionBlock())
		ereport(ERROR,
				(errcode(ERRCODE_NO_ACTIVE_SQL_TRANSACTION),
				 errmsg("kingres.lock_table_everywhere() must run in a transaction block"),
				 errhint("The locks are held to the end of the transaction; outside a block they would be released at once.")));

	relkind = get_rel_relkind(relid);
	if (relkind != RELKIND_RELATION && relkind != RELKIND_PARTITIONED_TABLE)
		ereport(ERROR,
				(errcode(ERRCODE_WRONG_OBJECT_TYPE),
				 errmsg("\"%s\" is not a table", get_rel_name(relid) ? get_rel_name(relid) : "(unknown)")));
	qualified = quote_qualified_identifier(get_namespace_name(get_rel_namespace(relid)), get_rel_name(relid));

	cat = kingres_shard_catalog();
	dt = NULL;
	if (cat->present && cat->local_node_id > 0)
	{
		/* a hash-distributed table, a reference table or a table of a distributed schema: the table exists on every node */
		dt = kingres_shard_lookup_dist_table(relid);
		if (dt == NULL)
			dt = kingres_shard_lookup_schema_table(cat, relid);
	}

	/*
	 * The nodes: this one first, then the other active primaries in node id
	 * order.  A table that is not distributed and not a reference table, a
	 * cluster that is not initialized and a session that another node of the
	 * cluster opened (the origin takes the locks on every node itself) are
	 * locked on this node only.
	 */
	if (dt != NULL && !kingres_shard_session_forwarded())
	{
		foreach(lc, cat->nodes)
		{
			KsNode	   *n = (KsNode *) lfirst(lc);

			if (n->is_active && n->is_primary && n->node_id != cat->local_node_id)
				nodes = lappend(nodes, n);
		}
		list_sort(nodes, compare_node_ids_for_lock);
	}

	until = TimestampTzPlusMilliseconds(GetCurrentTimestamp(), wait_ms);
	pause_us = 2000;
	for (;;)
	{
		who = try_local(relid);
		if (who == NULL)
			break;
		if (GetCurrentTimestamp() >= until)
			lock_busy(cat->local_node_id, qualified, wait_ms, who);
		CHECK_FOR_INTERRUPTS();
		pg_usleep(pause_us);
		pause_us = Min(pause_us * 2, 50000L);
	}

	foreach(lc, nodes)
	{
		KsNode	   *n = (KsNode *) lfirst(lc);
		KsConn	   *kc = kingres_shard_get_conn(n->host, n->port, false, NULL);

		/* A session that carries only a lock is still a writer: its loss must end the transaction. */
		kingres_shard_begin_write_xact(kc);
		until = TimestampTzPlusMilliseconds(GetCurrentTimestamp(), wait_ms);
		pause_us = 2000;
		for (;;)
		{
			who = try_remote(kc, qualified);
			if (who == NULL)
				break;
			if (GetCurrentTimestamp() >= until)
				lock_busy(n->node_id, qualified, wait_ms, who);
			CHECK_FOR_INTERRUPTS();
			pg_usleep(pause_us);
			pause_us = Min(pause_us * 2, 50000L);
		}
	}
	PG_RETURN_VOID();
}
