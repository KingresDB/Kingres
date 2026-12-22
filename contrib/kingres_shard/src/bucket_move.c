/*-------------------------------------------------------------------------
 *
 * bucket_move.c
 *	  The C primitives of moving a bucket from one shard group to another
 *	  (design/shard-phase4.md).  The orchestration itself (the phases, the
 *	  waits, the undo, the resumption) is PL/pgSQL in the install script; what
 *	  needs C is here:
 *
 *	  kingres.internal_node_exec(node_id, sql, timeout_ms) returns jsonb
 *		Run SQL on a node in a session of its own, outside every transaction of
 *		this backend, and return the rows as a JSON array of arrays of text.  A
 *		move has to commit its bookkeeping at once (so that other sessions and
 *		a restart see it), create slots and subscriptions (which cannot run in
 *		a transaction block) and wait for other nodes; all of that goes through
 *		this function.  Every wait is bounded and can be interrupted: the
 *		remote statement is cancelled and the session closed.  The session is
 *		a node-to-node session (node_conn.c): same options and token.
 *
 *	  kingres.internal_switch_bucket(move_id, switch_timeout_ms, cleanup_delay_s)
 *		The switch (design, "switching"): in one distributed two-phase
 *		transaction, lock the bucket's tables on the source, prove that the
 *		copy has replayed everything, attach the copies on the target, detach
 *		the partitions on the source, change the bucket map on every node.  It
 *		runs in a session of its own (the caller reaches it through
 *		internal_node_exec on this node), so that the ordinary commit protocol
 *		of node_conn.c (prepare everywhere, decision in kingres.dtx_log, commit
 *		prepared, recovery) decides the outcome.
 *
 *	  kingres.internal_attach_bucket / internal_detach_bucket
 *		The ATTACH and DETACH of one bucket partition, run on the node that
 *		attaches or detaches it.  The ProcessUtility hook refuses those
 *		statements for everyone else; these functions are the one exception
 *		and wrap exactly that statement in a scope that tells the hook (and
 *		the planner, for the validation join of a foreign key) to leave it
 *		alone.
 *
 *	  kingres.internal_subscription_conninfo(host, port)
 *		The connection string of the subscription of a move, built on the
 *		target from its own kingres_shard.node_conninfo, so that key paths
 *		never leave that node.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/bucket_move.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/genam.h"
#include "access/heapam.h"
#include "access/htup_details.h"
#include "access/table.h"
#include "access/tableam.h"
#include "access/xact.h"
#include "catalog/indexing.h"
#include "catalog/pg_authid.h"
#include "catalog/pg_inherits.h"
#include "catalog/pg_type_d.h"
#include "commands/dbcommands.h"
#include "executor/spi.h"
#include "fmgr.h"
#include "lib/stringinfo.h"
#include "miscadmin.h"
#include "storage/ipc.h"
#include "storage/latch.h"
#include "storage/lock.h"
#include "utils/acl.h"
#include "utils/builtins.h"
#include "utils/fmgroids.h"
#include "utils/guc.h"
#include "utils/inval.h"
#include "utils/json.h"
#include "utils/lsyscache.h"
#include "utils/memutils.h"
#include "utils/rel.h"
#include "utils/relcache.h"
#include "utils/snapmgr.h"
#include "utils/timestamp.h"
#include "utils/wait_classes.h"

#include "bucket_move.h"
#include "catalog.h"
#include "forward_auth.h"
#include "kingres_shard.h"
#include "node_admin.h"
#include "node_conn.h"
#include "ser_guard.h"
#include "utility.h"

PG_FUNCTION_INFO_V1(kingres_internal_node_exec);
PG_FUNCTION_INFO_V1(kingres_internal_switch_bucket);
PG_FUNCTION_INFO_V1(kingres_internal_attach_bucket);
PG_FUNCTION_INFO_V1(kingres_internal_ddl);
PG_FUNCTION_INFO_V1(kingres_internal_detach_bucket);
PG_FUNCTION_INFO_V1(kingres_internal_subscription_conninfo);
PG_FUNCTION_INFO_V1(kingres_internal_note_barrier);

/* ---------------------------------------------------------------------------
 * Control sessions
 * ---------------------------------------------------------------------------
 */

#define KS_MAX_CTL 16
#define KS_CTL_FAULT_LEN 512

typedef struct CtlConn
{
	char		host[KS_CONN_HOST_LEN];
	int			port;
	char		user[NAMEDATALEN];
	PGconn	   *conn;
	char		fault[KS_CTL_FAULT_LEN];	/* kingres_shard.fault_injection last sent */
	int64		barrier_gen;	/* a restore-point barrier this session raised and has not lowered; 0 none */
} CtlConn;

static CtlConn ctl_cache[KS_MAX_CTL];
static int	nctl = 0;

static bool ctl_exit_registered = false;

/*
 * Exit callback of a backend that opened control sessions (kingres.internal_node_exec() and the
 * calls of a bucket move, which the control plane makes about every 15 seconds): close every
 * cached session with a Terminate message.  Without it the process ends with the sockets open
 * and the node logs "could not receive data from client: Connection reset by peer" (over SSL
 * also "SSL error: unexpected eof") for each session that ended.  Only the Terminate message
 * is sent, and it never waits for a node that does not read (S3-07).  It is an on_proc_exit
 * callback, not before_shmem_exit: those run first, and the abort of the open transaction
 * (ShutdownPostgres) still uses the control sessions (ctl_xact_callback lowers a barrier).
 */
static void
ctl_close_at_exit(int code, Datum arg)
{
	int			i;

	for (i = 0; i < nctl; i++)
	{
		if (ctl_cache[i].conn != NULL)
		{
			(void) PQsetnonblocking(ctl_cache[i].conn, 1);
			PQfinish(ctl_cache[i].conn);
			ctl_cache[i].conn = NULL;
		}
	}
}

static void
ctl_discard(CtlConn *cc)
{
	if (cc->conn != NULL)
		PQfinish(cc->conn);
	cc->conn = NULL;
	cc->fault[0] = '\0';
	cc->barrier_gen = 0;
}

/* Ask the node to stop the running statement, waiting for the request for a bounded time only (S3-07). */
static void
ctl_cancel(CtlConn *cc)
{
	if (cc->conn == NULL)
		return;
	kingres_shard_cancel_with_deadline(cc->conn);
}

/*
 * The cached control session to host:port for the current user, connected (or
 * reconnected: a session that is closed, or left inside a transaction, is
 * replaced).
 */
static CtlConn *
ctl_get(const char *host, int port)
{
	const char *user = GetUserNameFromId(GetUserId(), false);
	CtlConn    *cc = NULL;
	char	   *err = NULL;
	int			i;

	for (i = 0; i < nctl; i++)
	{
		if (ctl_cache[i].port == port &&
			strcmp(ctl_cache[i].host, host) == 0 &&
			strcmp(ctl_cache[i].user, user) == 0)
		{
			cc = &ctl_cache[i];
			break;
		}
	}
	if (cc == NULL)
	{
		if (nctl == KS_MAX_CTL)
		{
			cc = &ctl_cache[0];
			ctl_discard(cc);
		}
		else
			cc = &ctl_cache[nctl++];
		memset(cc, 0, sizeof(*cc));
		strlcpy(cc->host, host, sizeof(cc->host));
		cc->port = port;
		strlcpy(cc->user, user, sizeof(cc->user));
	}

	if (cc->conn != NULL)
	{
		/* A restarted node closed the session; reading detects it. */
		(void) PQconsumeInput(cc->conn);
		if (PQstatus(cc->conn) == CONNECTION_OK)
			(void) PQconsumeInput(cc->conn);
		if (PQstatus(cc->conn) != CONNECTION_OK ||
			PQtransactionStatus(cc->conn) != PQTRANS_IDLE)
			ctl_discard(cc);
	}
	if (cc->conn == NULL)
	{
		if (!ctl_exit_registered)
		{
			on_proc_exit(ctl_close_at_exit, (Datum) 0);
			ctl_exit_registered = true;
		}
		cc->conn = kingres_shard_connect_control(host, port, &err);
		cc->fault[0] = '\0';
		if (cc->conn == NULL)
			ereport(ERROR,
					(errcode(ERRCODE_SQLCLIENT_UNABLE_TO_ESTABLISH_SQLCONNECTION),
					 errmsg("could not connect to node %s:%d", host, port),
					 errdetail_internal("%s", err)));
	}
	return cc;
}

/*
 * Run sql on the control session and return its last result (the caller
 * PQclears it, and looks at its status).  Waits at most timeout_ms, and can be
 * interrupted: in both cases the running statement is cancelled and the
 * session is closed.
 */
static PGresult *
ctl_run(CtlConn *cc, const char *sql, int timeout_ms)
{
	TimestampTz deadline = TimestampTzPlusMilliseconds(GetCurrentTimestamp(), timeout_ms);
	PGresult *volatile last = NULL;
	volatile bool ok = false;

	if (!PQsendQuery(cc->conn, sql))
	{
		char	   *msg = kingres_shard_conn_error_text(cc->conn);

		ctl_discard(cc);
		ereport(ERROR,
				(errcode(ERRCODE_CONNECTION_FAILURE),
				 errmsg("could not send a command to node %s:%d", cc->host, cc->port),
				 errdetail_internal("%s", msg)));
	}

	PG_TRY();
	{
		for (;;)
		{
			PGresult   *res;

			while (PQisBusy(cc->conn))
			{
				long		secs;
				int			usecs;
				long		ms;
				int			rc;

				TimestampDifference(GetCurrentTimestamp(), deadline, &secs, &usecs);
				ms = secs * 1000L + usecs / 1000;
				if (GetCurrentTimestamp() >= deadline || ms <= 0)
					ereport(ERROR,
							(errcode(ERRCODE_QUERY_CANCELED),
							 errmsg("timed out after %d ms waiting for node %s:%d",
									timeout_ms, cc->host, cc->port),
							 errdetail("The node accepted the session and did not answer: %.100s", sql)));
				rc = WaitLatchOrSocket(MyLatch,
									   WL_LATCH_SET | WL_SOCKET_READABLE | WL_TIMEOUT | WL_EXIT_ON_PM_DEATH,
									   PQsocket(cc->conn), Min(ms, 1000L), PG_WAIT_EXTENSION);
				if (rc & WL_LATCH_SET)
				{
					ResetLatch(MyLatch);
					CHECK_FOR_INTERRUPTS();
				}
				if (!PQconsumeInput(cc->conn))
					ereport(ERROR,
							(errcode(ERRCODE_CONNECTION_FAILURE),
							 errmsg("lost the connection to node %s:%d", cc->host, cc->port),
							 errdetail_internal("%s", kingres_shard_conn_error_text(cc->conn))));
			}
			res = PQgetResult(cc->conn);
			if (res == NULL)
				break;
			PQclear(last);
			last = res;
			if (PQresultStatus(res) == PGRES_COPY_IN ||
				PQresultStatus(res) == PGRES_COPY_OUT ||
				PQresultStatus(res) == PGRES_COPY_BOTH)
				ereport(ERROR,
						(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
						 errmsg("COPY is not supported on a control session")));
		}
		ok = true;
	}
	PG_FINALLY();
	{
		if (!ok)
		{
			ctl_cancel(cc);
			ctl_discard(cc);
			PQclear(last);
		}
	}
	PG_END_TRY();
	return last;
}

/* Raise the error held by res (which is cleared) with the remote SQLSTATE. */
static void
ctl_raise(CtlConn *cc, PGresult *res)
{
	int			sqlstate = kingres_shard_result_sqlstate(res);
	const char *s;
	char	   *primary = NULL;
	char	   *detail = NULL;
	char	   *hint = NULL;

	if (res != NULL)
	{
		if ((s = PQresultErrorField(res, PG_DIAG_MESSAGE_PRIMARY)) != NULL)
			primary = pstrdup(s);
		if ((s = PQresultErrorField(res, PG_DIAG_MESSAGE_DETAIL)) != NULL)
			detail = pstrdup(s);
		if ((s = PQresultErrorField(res, PG_DIAG_MESSAGE_HINT)) != NULL)
			hint = pstrdup(s);
		PQclear(res);
	}
	if (sqlstate == 0)
		sqlstate = ERRCODE_CONNECTION_FAILURE;
	if (PQstatus(cc->conn) != CONNECTION_OK)
		ctl_discard(cc);
	if (primary == NULL)
		primary = pstrdup("no result");

	ereport(ERROR,
			(errcode(sqlstate),
			 errmsg_internal("%s", primary),
			 detail ? errdetail_internal("%s", detail) : 0,
			 hint ? errhint("%s", hint) : 0,
			 errcontext("remote node %s:%d", cc->host, cc->port)));
}

/*
 * Copy the fault injection setting of this session to the control session, so
 * that a point inside a function that runs there fires there.
 */
static void
ctl_sync_fault(CtlConn *cc)
{
	const char *spec = kingres_shard_fault_spec();
	PGresult   *res;
	char	   *sql;

	if (strcmp(spec, cc->fault) == 0)
		return;
	if (strlen(spec) >= sizeof(cc->fault))
		ereport(ERROR,
				(errcode(ERRCODE_INVALID_PARAMETER_VALUE),
				 errmsg("kingres_shard.fault_injection is too long to copy to a control session")));
	if (spec[0] == '\0')
		sql = pstrdup("RESET kingres_shard.fault_injection");
	else
		sql = psprintf("SET kingres_shard.fault_injection = %s", quote_literal_cstr(spec));
	res = ctl_run(cc, sql, kingres_shard_node_timeout * 1000);
	if (PQresultStatus(res) != PGRES_COMMAND_OK)
		ctl_raise(cc, res);
	PQclear(res);
	strlcpy(cc->fault, spec, sizeof(cc->fault));
}

/* The rows of a result as a JSON array of arrays of text (null for NULL). */
static Datum
result_to_jsonb(PGresult *res)
{
	StringInfoData buf;
	int			nrows = PQntuples(res);
	int			ncols = PQnfields(res);
	int			r;
	int			c;

	initStringInfo(&buf);
	appendStringInfoChar(&buf, '[');
	for (r = 0; r < nrows; r++)
	{
		if (r > 0)
			appendStringInfoChar(&buf, ',');
		appendStringInfoChar(&buf, '[');
		for (c = 0; c < ncols; c++)
		{
			if (c > 0)
				appendStringInfoChar(&buf, ',');
			if (PQgetisnull(res, r, c))
				appendStringInfoString(&buf, "null");
			else
				escape_json(&buf, PQgetvalue(res, r, c));
		}
		appendStringInfoChar(&buf, ']');
	}
	appendStringInfoChar(&buf, ']');
	return DirectFunctionCall1(jsonb_in, CStringGetDatum(buf.data));
}

static void
require_superuser(const char *what)
{
	if (!superuser())
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied for %s", what),
				 errdetail("Moving buckets is for superusers: it creates publications, subscriptions and replication slots on the nodes.")));
}

/*
 * kingres.internal_node_exec(node_id int, sql text, timeout_ms int) returns jsonb
 */
Datum
kingres_internal_node_exec(PG_FUNCTION_ARGS)
{
	int			node_id = PG_GETARG_INT32(0);
	char	   *sql = text_to_cstring(PG_GETARG_TEXT_PP(1));
	int			timeout_ms = PG_ARGISNULL(2) ? kingres_shard_node_timeout * 1000 : PG_GETARG_INT32(2);
	const KsNode *n;
	char	   *host;
	int			port;
	CtlConn    *cc;
	PGresult   *res;
	Datum		result;

	require_superuser("kingres.internal_node_exec()");
	if (timeout_ms < 1)
		timeout_ms = 1;
	n = kingres_shard_node_by_id(node_id);
	if (n == NULL)
		ereport(ERROR,
				(errcode(ERRCODE_UNDEFINED_OBJECT),
				 errmsg("node %d does not exist", node_id)));
	host = pstrdup(n->host);
	port = n->port;

	cc = ctl_get(host, port);
	ctl_sync_fault(cc);
	res = ctl_run(cc, sql, timeout_ms);
	if (res == NULL ||
		(PQresultStatus(res) != PGRES_COMMAND_OK &&
		 PQresultStatus(res) != PGRES_TUPLES_OK &&
		 PQresultStatus(res) != PGRES_EMPTY_QUERY))
		ctl_raise(cc, res);
	result = result_to_jsonb(res);
	PQclear(res);
	PG_RETURN_DATUM(result);
}

/*
 * kingres.internal_note_barrier(node_id int, generation bigint) returns void
 *
 * See the install script.  The barrier is lowered by the abort callback below
 * when the transaction ends in an error or a cancel.
 */
Datum
kingres_internal_note_barrier(PG_FUNCTION_ARGS)
{
	int			node_id = PG_GETARG_INT32(0);
	int64		gen = PG_GETARG_INT64(1);
	const KsNode *n;
	char	   *host;
	int			port;

	require_superuser("kingres.internal_note_barrier()");
	n = kingres_shard_node_by_id(node_id);
	if (n == NULL)
		ereport(ERROR,
				(errcode(ERRCODE_UNDEFINED_OBJECT),
				 errmsg("node %d does not exist", node_id)));
	host = pstrdup(n->host);
	port = n->port;
	ctl_get(host, port)->barrier_gen = gen;
	PG_RETURN_VOID();
}

/*
 * The abort of the transaction that raised a barrier lowers it, over the
 * control session that raised it (when that session is still usable: a session
 * whose command was cancelled has been closed, and the node lowers the barrier of
 * a session that ended).  Nothing is thrown, and every wait is bounded.
 */
static void
ctl_xact_callback(XactEvent event, void *arg)
{
	int			i;

	if (event != XACT_EVENT_ABORT)
		return;
	for (i = 0; i < nctl; i++)
	{
		CtlConn    *cc = &ctl_cache[i];
		char		sql[160];
		PGresult   *res;

		if (cc->barrier_gen == 0)
			continue;
		if (cc->conn == NULL || PQstatus(cc->conn) != CONNECTION_OK ||
			PQtransactionStatus(cc->conn) != PQTRANS_IDLE)
		{
			ctl_discard(cc);
			continue;
		}
		snprintf(sql, sizeof(sql),
				 "SELECT " KINGRES_SHARD_SCHEMA ".internal_restore_barrier('off', NULL, " INT64_FORMAT ")",
				 cc->barrier_gen);
		res = kingres_shard_bounded_exec(cc->conn, sql, false);
		if (res == NULL || PQresultStatus(res) != PGRES_TUPLES_OK)
			ctl_discard(cc);
		PQclear(res);
		cc->barrier_gen = 0;
	}
}

/* ---------------------------------------------------------------------------
 * Held sessions (phase 23, the cut of a table snapshot)
 *
 * A control session is returned to the pool between two calls and one that is left inside a
 * transaction is discarded (ctl_get).  The cut of a snapshot of a distributed table needs the
 * opposite: on every node a REPEATABLE READ transaction that takes its snapshot while the barrier
 * of create_restore_point() is up and that is used for the copy after the barrier is lowered.  A
 * held session is such a session: opened by kingres.internal_session_open(node), used by
 * kingres.internal_session_exec(handle, sql, timeout), closed by internal_session_close(handle),
 * by internal_session_close_all() and, whatever the caller does, at the end of the transaction of
 * the backend (commit, abort or prepare); closing a session with an open transaction rolls it back
 * on the node.  At most KS_MAX_HELD at a time.
 * ---------------------------------------------------------------------------
 */

#define KS_MAX_HELD 16

static CtlConn held_sessions[KS_MAX_HELD];
static bool held_used[KS_MAX_HELD];

PG_FUNCTION_INFO_V1(kingres_internal_session_open);
PG_FUNCTION_INFO_V1(kingres_internal_session_exec);
PG_FUNCTION_INFO_V1(kingres_internal_session_close);
PG_FUNCTION_INFO_V1(kingres_internal_session_close_all);

static void
held_close(int i)
{
	if (!held_used[i])
		return;
	ctl_discard(&held_sessions[i]);
	held_used[i] = false;
}

static void
held_close_all(void)
{
	int			i;

	for (i = 0; i < KS_MAX_HELD; i++)
		held_close(i);
}

static void
held_xact_callback(XactEvent event, void *arg)
{
	switch (event)
	{
		case XACT_EVENT_COMMIT:
		case XACT_EVENT_ABORT:
		case XACT_EVENT_PREPARE:
			held_close_all();
			break;
		default:
			break;
	}
}

/* kingres.internal_session_open(node_id int) returns int: the handle of a new session to the node. */
Datum
kingres_internal_session_open(PG_FUNCTION_ARGS)
{
	int			node_id = PG_GETARG_INT32(0);
	const KsNode *n;
	int			i;
	char	   *err = NULL;
	CtlConn    *cc;

	require_superuser("kingres.internal_session_open()");
	n = kingres_shard_node_by_id(node_id);
	if (n == NULL)
		ereport(ERROR,
				(errcode(ERRCODE_UNDEFINED_OBJECT),
				 errmsg("node %d does not exist", node_id)));
	for (i = 0; i < KS_MAX_HELD; i++)
		if (!held_used[i])
			break;
	if (i == KS_MAX_HELD)
		ereport(ERROR,
				(errcode(ERRCODE_CONFIGURATION_LIMIT_EXCEEDED),
				 errmsg("too many held sessions (%d)", KS_MAX_HELD)));
	cc = &held_sessions[i];
	memset(cc, 0, sizeof(*cc));
	strlcpy(cc->host, n->host, sizeof(cc->host));
	cc->port = n->port;
	strlcpy(cc->user, GetUserNameFromId(GetUserId(), false), sizeof(cc->user));
	cc->conn = kingres_shard_connect_control(cc->host, cc->port, &err);
	if (cc->conn == NULL)
		ereport(ERROR,
				(errcode(ERRCODE_SQLCLIENT_UNABLE_TO_ESTABLISH_SQLCONNECTION),
				 errmsg("could not connect to node %s:%d", cc->host, cc->port),
				 errdetail_internal("%s", err)));
	held_used[i] = true;
	PG_RETURN_INT32(i + 1);
}

/* kingres.internal_session_exec(handle int, sql text, timeout_ms int) returns jsonb: the rows, as internal_node_exec. */
Datum
kingres_internal_session_exec(PG_FUNCTION_ARGS)
{
	int			handle = PG_GETARG_INT32(0);
	char	   *sql = text_to_cstring(PG_GETARG_TEXT_PP(1));
	int			timeout_ms = PG_ARGISNULL(2) ? kingres_shard_node_timeout * 1000 : PG_GETARG_INT32(2);
	CtlConn    *cc;
	PGresult   *res;
	Datum		result;

	require_superuser("kingres.internal_session_exec()");
	if (handle < 1 || handle > KS_MAX_HELD || !held_used[handle - 1])
		ereport(ERROR,
				(errcode(ERRCODE_INVALID_PARAMETER_VALUE),
				 errmsg("there is no held session %d", handle)));
	if (timeout_ms < 1)
		timeout_ms = 1;
	cc = &held_sessions[handle - 1];
	if (cc->conn == NULL)
	{
		held_used[handle - 1] = false;
		ereport(ERROR,
				(errcode(ERRCODE_CONNECTION_FAILURE),
				 errmsg("the held session to node %s:%d was lost", cc->host, cc->port)));
	}
	res = ctl_run(cc, sql, timeout_ms);
	if (res == NULL ||
		(PQresultStatus(res) != PGRES_COMMAND_OK &&
		 PQresultStatus(res) != PGRES_TUPLES_OK &&
		 PQresultStatus(res) != PGRES_EMPTY_QUERY))
		ctl_raise(cc, res);
	result = result_to_jsonb(res);
	PQclear(res);
	PG_RETURN_DATUM(result);
}

/* kingres.internal_session_close(handle int) returns void: closing a session that is not held is not an error. */
Datum
kingres_internal_session_close(PG_FUNCTION_ARGS)
{
	int			handle = PG_GETARG_INT32(0);

	require_superuser("kingres.internal_session_close()");
	if (handle >= 1 && handle <= KS_MAX_HELD)
		held_close(handle - 1);
	PG_RETURN_VOID();
}

Datum
kingres_internal_session_close_all(PG_FUNCTION_ARGS)
{
	require_superuser("kingres.internal_session_close_all()");
	held_close_all();
	PG_RETURN_VOID();
}

void
kingres_shard_ctl_init(void)
{
	RegisterXactCallback(ctl_xact_callback, NULL);
	RegisterXactCallback(held_xact_callback, NULL);
}

/*
 * Run a statement on a control session; any error is raised.  Returns the
 * result, which the caller clears.
 */
static PGresult *
ctl_must(const char *host, int port, const char *sql, int timeout_ms)
{
	CtlConn    *cc = ctl_get(host, port);
	PGresult   *res;

	ctl_sync_fault(cc);
	res = ctl_run(cc, sql, timeout_ms);
	if (res == NULL ||
		(PQresultStatus(res) != PGRES_COMMAND_OK &&
		 PQresultStatus(res) != PGRES_TUPLES_OK))
		ctl_raise(cc, res);
	return res;
}

/* ---------------------------------------------------------------------------
 * The mark of a live move
 * ---------------------------------------------------------------------------
 */

/*
 * The session that runs a move holds a session-level lock on a tag of its own
 * (an advisory lock tag with a fourth field that the SQL advisory functions
 * never use, so no application key can collide with it).  Whoever finds it held
 * knows the move is alive: resume_bucket_moves() leaves it alone.  The lock is
 * released when the session ends, however it ends.  A row lock on the record
 * of the move would do the same, but it gives the running session a transaction
 * id, and the slot of the move waits for every transaction that has one.
 */
static void
move_locktag(int64 move_id, LOCKTAG *tag)
{
	SET_LOCKTAG_ADVISORY(*tag, MyDatabaseId,
						 (uint32) (((uint64) move_id) >> 32), (uint32) move_id, 3);
}

PG_FUNCTION_INFO_V1(kingres_internal_move_lock);
PG_FUNCTION_INFO_V1(kingres_internal_move_unlock);
PG_FUNCTION_INFO_V1(kingres_internal_move_alive);
PG_FUNCTION_INFO_V1(kingres_internal_move_group_take);
PG_FUNCTION_INFO_V1(kingres_internal_move_group_drop);
PG_FUNCTION_INFO_V1(kingres_internal_move_group_held);

/*
 * Take a session lock by trying, until kingres_shard.node_timeout seconds have
 * passed (a cancel is honoured between two tries); object_in_use when it is
 * not got.  The only other holders of these tags are the probes below, which
 * hold a tag for an instant, and a session that really holds it.
 */
static void
move_take_bounded(const LOCKTAG *tag, const char *what)
{
	TimestampTz end = TimestampTzPlusMilliseconds(GetCurrentTimestamp(),
												  kingres_shard_node_timeout * 1000);

	for (;;)
	{
		if (LockAcquire(tag, ExclusiveLock, true, true) != LOCKACQUIRE_NOT_AVAIL)
			return;
		CHECK_FOR_INTERRUPTS();
		if (GetCurrentTimestamp() >= end)
			ereport(ERROR,
					(errcode(ERRCODE_OBJECT_IN_USE),
					 errmsg("%s", what),
					 errhint("Another session holds it; see kingres.bucket_move and pg_locks.")));
		pg_usleep(20000L);
	}
}

/*
 * Let go of a session lock completely: as often as this session took it (a session that took it twice,
 * after a leak or a second call, holds a count of two), with no warning when it holds nothing.
 */
static void
move_drop_if_held(const LOCKTAG *tag)
{
	while (LockHeldByMe(tag, ExclusiveLock, false))
	{
		if (!LockRelease(tag, ExclusiveLock, true))
			break;					/* not a session hold: nothing more to let go of here */
	}
}

/*
 * Whether another session holds the lock.  There is no interrupt check between
 * the try and the release, so a cancel cannot leave the probe's lock behind.
 */
static bool
move_probe(const LOCKTAG *tag)
{
	if (LockAcquire(tag, ExclusiveLock, true, true) == LOCKACQUIRE_NOT_AVAIL)
		return true;
	(void) LockRelease(tag, ExclusiveLock, true);
	return false;
}

Datum
kingres_internal_move_lock(PG_FUNCTION_ARGS)
{
	LOCKTAG		tag;
	int64		id = PG_GETARG_INT64(0);

	require_superuser("kingres.internal_move_lock()");
	move_locktag(id, &tag);
	move_take_bounded(&tag, psprintf("the live mark of bucket move " INT64_FORMAT " is held by another session", id));
	PG_RETURN_VOID();
}

Datum
kingres_internal_move_unlock(PG_FUNCTION_ARGS)
{
	LOCKTAG		tag;

	require_superuser("kingres.internal_move_unlock()");
	move_locktag(PG_GETARG_INT64(0), &tag);
	move_drop_if_held(&tag);
	PG_RETURN_VOID();
}

/* The probe of the mark alone; SQL kingres.internal_move_mark_held().  internal_move_alive() in SQL looks at the lock of the start first. */
Datum
kingres_internal_move_alive(PG_FUNCTION_ARGS)
{
	LOCKTAG		tag;

	require_superuser("kingres.internal_move_alive()");
	move_locktag(PG_GETARG_INT64(0), &tag);
	PG_RETURN_BOOL(move_probe(&tag));
}

/*
 * The lock of the start of a move.  The record of a move is written and
 * committed by a session of its own, and the live mark above is taken by the
 * caller afterwards; in between the record is visible and nobody holds the
 * mark, so the recovery worker (or a check) would take the move for dead and
 * undo it under the caller.  The caller therefore holds this lock, keyed by
 * (colocation group, bucket), from before the record is written until it holds
 * the mark, and the probe (internal_move_alive in SQL) looks at it first.  Like
 * the mark it has a fourth field that the SQL advisory functions never use.
 */
static void
move_group_locktag(int32 colo, int32 bucket, LOCKTAG *tag)
{
	SET_LOCKTAG_ADVISORY(*tag, MyDatabaseId, (uint32) colo, (uint32) bucket, 4);
}

Datum
kingres_internal_move_group_take(PG_FUNCTION_ARGS)
{
	LOCKTAG		tag;
	int32		colo = PG_GETARG_INT32(0);
	int32		bucket = PG_GETARG_INT32(1);

	require_superuser("kingres.internal_move_group_take()");
	move_group_locktag(colo, bucket, &tag);
	move_take_bounded(&tag, psprintf("bucket %d of colocation group %d is being started by another session", bucket, colo));
	PG_RETURN_VOID();
}

Datum
kingres_internal_move_group_drop(PG_FUNCTION_ARGS)
{
	LOCKTAG		tag;

	require_superuser("kingres.internal_move_group_drop()");
	move_group_locktag(PG_GETARG_INT32(0), PG_GETARG_INT32(1), &tag);
	move_drop_if_held(&tag);
	PG_RETURN_VOID();
}

Datum
kingres_internal_move_group_held(PG_FUNCTION_ARGS)
{
	LOCKTAG		tag;

	require_superuser("kingres.internal_move_group_held()");
	move_group_locktag(PG_GETARG_INT32(0), PG_GETARG_INT32(1), &tag);
	PG_RETURN_BOOL(move_probe(&tag));
}

/*
 * kingres.internal_move_release(move_id, colocation_id, bucket): lets go of the mark of the move and of the lock of
 * the start in one call (no interrupt check between the two), whichever of the arguments are null.  The handler of
 * move_bucket() calls it on every way out, also when a second cancel hit the undo.
 */
PG_FUNCTION_INFO_V1(kingres_internal_move_release);

Datum
kingres_internal_move_release(PG_FUNCTION_ARGS)
{
	LOCKTAG		tag;

	require_superuser("kingres.internal_move_release()");
	if (!PG_ARGISNULL(0))
	{
		move_locktag(PG_GETARG_INT64(0), &tag);
		move_drop_if_held(&tag);
	}
	if (!PG_ARGISNULL(1) && !PG_ARGISNULL(2))
	{
		move_group_locktag(PG_GETARG_INT32(1), PG_GETARG_INT32(2), &tag);
		move_drop_if_held(&tag);
	}
	PG_RETURN_VOID();
}

/*
 * require_node_session
 *
 * The helpers below are called by the sessions that other nodes open (the
 * distributed scan, a fan-out write), which run as the role of the user whose
 * statement it is, so they cannot be limited to superusers.  They answer the
 * session that proved it comes from a node of the cluster, a superuser, and a
 * role that may read the table the answer is about (review finding S4-06): an
 * ordinary role learns nothing about the placement of tables it cannot see and
 * cannot make this backend forget cache entries of relations it chooses.
 */
static void
require_node_session(Oid parent)
{
	if (superuser() || kingres_shard_session_forwarded())
		return;
	if (OidIsValid(parent) && kingres_shard_lookup_dist_table(parent) != NULL &&
		pg_class_aclcheck(parent, GetUserId(), ACL_SELECT) == ACLCHECK_OK)
		return;
	ereport(ERROR,
			(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
			 errmsg("permission denied for the internal functions of kingres_shard")));
}

/*
 * kingres.internal_map_version() returns bigint
 *
 * The latest committed version of the bucket map on this node, whatever the
 * snapshot of the transaction is.  (The distributed scan and the fan-out write
 * compare the placement of the colocation group instead, below: the version
 * counts every change of the catalog.)
 */
PG_FUNCTION_INFO_V1(kingres_internal_map_version);

Datum
kingres_internal_map_version(PG_FUNCTION_ARGS)
{
	int64		version;

	require_node_session(InvalidOid);
	version = kingres_shard_map_version_now();

	if (version < 0)
		PG_RETURN_NULL();
	PG_RETURN_INT64(version);
}

/*
 * kingres.internal_placement_hash(colocation_id int, parent regclass default null)
 * returns bigint
 *
 * The placement of the colocation group on this node as one number (which group
 * holds each bucket), from the latest committed state of the catalog whatever the
 * snapshot of the transaction is.  A fragment of a distributed scan asks for it
 * before it opens its cursor and again after (design/shard-phase4.md, "The map
 * version rule"): the partitions of a node change only in the transaction that
 * also changes its placement, so when the two answers and the origin's are equal,
 * no switch committed on this node in between, and the cursor reads the partitions
 * of that placement.
 *
 * With the parent table, the first call also makes sure that the partition list
 * the cursor will plan with is not older than the answer: a backend that has not
 * seen this placement of the table before forgets its relcache entry of the
 * parent.  (A commit becomes visible a moment before its invalidation messages
 * reach the other backends; without this a long-lived session could read the new
 * placement and plan with the old partitions.)
 */
PG_FUNCTION_INFO_V1(kingres_internal_placement_hash);

#define KS_SEEN_PARENTS 16

Datum
kingres_internal_placement_hash(PG_FUNCTION_ARGS)
{
	static struct
	{
		Oid			parent;
		int64		hash;
	}			seen[KS_SEEN_PARENTS];
	static int	next_slot = 0;
	int64		h;

	require_node_session(PG_ARGISNULL(1) ? InvalidOid : PG_GETARG_OID(1));
	h = kingres_shard_placement_hash_now(PG_GETARG_INT32(0));

	if (!PG_ARGISNULL(1))
	{
		Oid			parent = PG_GETARG_OID(1);
		int			i;
		bool		known = false;

		for (i = 0; i < KS_SEEN_PARENTS; i++)
		{
			if (seen[i].parent == parent)
			{
				known = (seen[i].hash == h);
				seen[i].hash = h;
				break;
			}
		}
		if (i == KS_SEEN_PARENTS)
		{
			seen[next_slot].parent = parent;
			seen[next_slot].hash = h;
			next_slot = (next_slot + 1) % KS_SEEN_PARENTS;
		}
		if (!known)
		{
			/* The rebuild must not use a catalog snapshot older than the answer. */
			InvalidateCatalogSnapshot();
			RelationCacheInvalidateEntry(parent);
		}
	}
	PG_RETURN_INT64(h);
}

/*
 * kingres.internal_partition_identity(parent regclass) returns bigint
 *
 * The identity of the set of partitions attached to the table on this node, from
 * the latest committed state (catalog.c, kingres_shard_partition_identity_now).
 * A scan asks for it together with the placement before it declares its cursor
 * on this node and again after, and the two answers must be equal: the placement
 * alone cannot tell that a bucket left and came back in between.
 */
PG_FUNCTION_INFO_V1(kingres_internal_partition_identity);

Datum
kingres_internal_partition_identity(PG_FUNCTION_ARGS)
{
	if (PG_ARGISNULL(0))
		PG_RETURN_NULL();
	/* Like the other helpers: a node session, a superuser or a role that may read the table. */
	require_node_session(PG_GETARG_OID(0));
	PG_RETURN_INT64(kingres_shard_partition_identity_now(PG_GETARG_OID(0)));
}

/*
 * check_partitions_in_snapshot
 *
 * A transaction that works from one snapshot (REPEATABLE READ, SERIALIZABLE) and
 * reads a distributed table through the partitions of this node must not meet a
 * partition that arrived after its snapshot: the rows of a bucket that a move
 * copied here were written by transactions that the snapshot does not see, so the
 * transaction would read the table without that bucket, which the other nodes no
 * longer serve either (review of 0.3, "long REPEATABLE READ and SERIALIZABLE
 * transactions").  An answer that silently lacks rows is wrong; the transaction
 * is told to retry, as for any other serialization failure.  The partitions that
 * the snapshot sees are those whose pg_inherits row it sees (the attach of the
 * switch writes it); the latest state has more of them when one arrived.
 */
static void
check_partitions_in_snapshot(Oid parent)
{
	Relation	inh;
	ScanKeyData key;
	int			seen = 0;
	int			latest = 0;
	int			pass;

	if (!IsolationUsesXactSnapshot() || !FirstSnapshotSet)
		return;

	ScanKeyInit(&key, Anum_pg_inherits_inhparent, BTEqualStrategyNumber,
				F_OIDEQ, ObjectIdGetDatum(parent));
	inh = table_open(InheritsRelationId, AccessShareLock);
	for (pass = 0; pass < 2; pass++)
	{
		Snapshot	snapshot = RegisterSnapshot(pass == 0 ? GetTransactionSnapshot() : GetLatestSnapshot());
		SysScanDesc scan = systable_beginscan(inh, InheritsParentIndexId, true,
											  snapshot, 1, &key);

		while (systable_getnext(scan) != NULL)
		{
			if (pass == 0)
				seen++;
			else
				latest++;
		}
		systable_endscan(scan);
		UnregisterSnapshot(snapshot);
	}
	table_close(inh, AccessShareLock);

	if (latest > seen)
		ereport(ERROR,
				(errcode(ERRCODE_T_R_SERIALIZATION_FAILURE),
				 errmsg("could not serialize access: a bucket of table \"%s\" moved to this node after the snapshot of the transaction was taken",
						get_rel_name(parent)),
				 errdetail("The rows of the bucket were written after the snapshot, so the transaction cannot read them."),
				 errhint("The transaction can be retried.")));
}

/*
 * kingres_shard_ensure_fresh_partitions
 *
 * Called by the planner hook for every distributed table of a statement, after
 * the catalog cache of this backend has been read and before the statement is
 * planned.  The cache says which buckets this node has; the partition list of
 * the table that the planner will use comes from the relcache.  Both change in
 * the transaction of a switch, but they reach a backend by different paths: the
 * cache is rebuilt from the latest committed state of the catalog tables, the
 * relcache entry of the table only when this backend processes the switch's
 * invalidation messages, and a backend can read the new map after the commit
 * and before (or without) processing them (it processes them when it starts a
 * transaction or takes a lock it did not hold, not when it reads the cache; and
 * a commit is visible a moment before its messages are queued).  A statement
 * for a bucket that arrived on this node would then be planned against a
 * partition list without the partition, and answer "no rows".
 *
 * So the partition list is made at least as new as the cache: a backend remembers
 * for which version of the map it last rebuilt the relcache entry of each table
 * (the version of the map counts every switch, and the transaction that changes
 * the partitions changes it), and rebuilds the entry, from the catalog as it is
 * now, when the version it plans with is another.  The rebuild itself is what the
 * invalidation message would have done.
 */
#define KS_FRESH_SLOTS 32

void
kingres_shard_ensure_fresh_partitions(Oid parent, int64 map_version)
{
	static struct
	{
		Oid			parent;
		int64		version;
	}			fresh[KS_FRESH_SLOTS];
	static int	next_slot = 0;
	int			i;

	check_partitions_in_snapshot(parent);

	for (i = 0; i < KS_FRESH_SLOTS; i++)
	{
		if (fresh[i].parent == parent)
		{
			if (fresh[i].version == map_version)
				return;
			break;
		}
	}
	if (i == KS_FRESH_SLOTS)
	{
		i = next_slot;
		next_slot = (next_slot + 1) % KS_FRESH_SLOTS;
	}
	fresh[i].parent = parent;
	fresh[i].version = map_version;

	/* The rebuild must not use a catalog snapshot older than the map just read. */
	InvalidateCatalogSnapshot();
	RelationCacheInvalidateEntry(parent);
}

/* ---------------------------------------------------------------------------
 * The cluster lock and the guard of DDL
 * ---------------------------------------------------------------------------
 */

/*
 * kingres_shard_assert_no_move
 *
 * See bucket_move.h.
 */
void
kingres_shard_assert_no_move(int colocation_id)
{
	Oid			argtypes[1] = {INT4OID};
	Datum		values[1];
	int			found = 0;
	int64		claimed = 0;
	bool		claim_is_conversion = false;
	int64		splitting = 0;
	Oid			save_uid;
	int			save_sec;
	int			ret;
	int			nest;

	if (!OidIsValid(kingres_shard_catalog_relid("bucket_move")))
		return;
	values[0] = Int32GetDatum(colocation_id);
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	/*
	 * The records of moves are readable by their owner only (review finding
	 * S4-07), and this runs for the role that changes a table, who may be an
	 * ordinary owner of it: read them as the owner of the catalog.
	 */
	GetUserIdAndSecContext(&save_uid, &save_sec);
	SetUserIdAndSecContext(BOOTSTRAP_SUPERUSERID, save_sec | SECURITY_LOCAL_USERID_CHANGE);
	/* the session's search_path is not trusted here (XSP-02): the system catalogs alone, for the block */
	nest = NewGUCNestLevel();
	(void) set_config_option("search_path", "pg_catalog, pg_temp", PGC_USERSET,
							 PGC_S_SESSION, GUC_ACTION_SAVE, true, 0, false);
	ret = SPI_execute_with_args("SELECT m.move_id FROM " KINGRES_SHARD_SCHEMA ".bucket_move m "
							  "WHERE m.colocation_id OPERATOR(pg_catalog.=) $1 "
							  "AND m.phase OPERATOR(pg_catalog.=) ANY (ARRAY['preparing', 'copying', 'catching_up', 'switching']::pg_catalog.text[]) "
							  "LIMIT 1",
							  1, argtypes, values, NULL, true, 0);
	if (ret != SPI_OK_SELECT)
		elog(ERROR, "could not look for bucket moves");
	if (SPI_processed > 0)
	{
		bool		isnull;

		found = (int) DatumGetInt64(SPI_getbinval(SPI_tuptable->vals[0],
												   SPI_tuptable->tupdesc, 1, &isnull));
	}
	/* A table operation that claims the group (0.7) is the other thing a move must not meet. */
	if (found == 0 && OidIsValid(kingres_shard_catalog_relid("table_operation_lock")))
	{
		ret = SPI_execute_with_args("SELECT l.op_id, (o.kind OPERATOR(pg_catalog.=) 'convert_leaf') FROM " KINGRES_SHARD_SCHEMA ".table_operation_lock l "
									"JOIN " KINGRES_SHARD_SCHEMA ".table_operation o ON o.op_id OPERATOR(pg_catalog.=) l.op_id "
									"WHERE l.colocation_id OPERATOR(pg_catalog.=) $1",
									1, argtypes, values, NULL, true, 0);
		if (ret != SPI_OK_SELECT)
			elog(ERROR, "could not look for table operations");
		if (SPI_processed > 0)
		{
			bool		isnull;

			claimed = DatumGetInt64(SPI_getbinval(SPI_tuptable->vals[0],
												  SPI_tuptable->tupdesc, 1, &isnull));
			claim_is_conversion = DatumGetBool(SPI_getbinval(SPI_tuptable->vals[0],
															 SPI_tuptable->tupdesc, 2, &isnull));
		}
	}
	/* A split of a bucket of the group (0.8): its children are copies that do not see a change of the tables. */
	if (found == 0 && claimed == 0 && OidIsValid(kingres_shard_catalog_relid("bucket_split")))
	{
		ret = SPI_execute_with_args("SELECT s.split_id FROM " KINGRES_SHARD_SCHEMA ".bucket_split s "
									"WHERE s.colocation_id OPERATOR(pg_catalog.=) $1 "
									"AND s.phase OPERATOR(pg_catalog.=) ANY (ARRAY['preparing', 'copying', 'catching_up', 'switching']::pg_catalog.text[]) LIMIT 1",
									1, argtypes, values, NULL, true, 0);
		if (ret != SPI_OK_SELECT)
			elog(ERROR, "could not look for bucket splits");
		if (SPI_processed > 0)
		{
			bool		isnull;

			splitting = DatumGetInt64(SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1, &isnull));
		}
	}
	AtEOXact_GUC(true, nest);
	SetUserIdAndSecContext(save_uid, save_sec);
	SPI_finish();
	if (splitting > 0)
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_IN_USE),
				 errmsg("a bucket of colocation group %d is being split (split " INT64_FORMAT ")", colocation_id, splitting),
				 errdetail("The statement would change the tables of the group while the children of the bucket are copied."),
				 errhint("Wait for the split to finish, or cancel it with kingres.cancel_bucket_split(); see kingres.bucket_split.")));
	if (found > 0)
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_IN_USE),
				 errmsg("a bucket of colocation group %d is being moved (move %d)",
						colocation_id, found),
				 errdetail("The statement would change the tables of the group while the copy of the bucket on the target does not see it."),
				 errhint("Wait for the move to finish, or cancel it with kingres.cancel_bucket_move(); see kingres.bucket_move.")));
	if (claimed > 0)
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_IN_USE),
				 errmsg("colocation group %d is used by table operation " INT64_FORMAT,
						colocation_id, claimed),
				 errdetail("The statement would change the tables of the group while the operation copies them."),
				 claim_is_conversion ?
				 errhint("The leaves of a partition are being converted: wait for the conversion to end. A claim that nobody holds any more is reported by kingres.check_cluster() and released by kingres.cancel_table_operation(" INT64_FORMAT ").", claimed) :
				 errhint("Wait for the operation to finish, or cancel it; see kingres.table_operations.")));
}

/* ---------------------------------------------------------------------------
 * The switch
 * ---------------------------------------------------------------------------
 */

typedef struct MoveTable
{
	char	   *qualified;		/* quoted schema.table of the parent */
	char	   *partition;		/* quoted schema.table of the partition of the moving bucket */
} MoveTable;

static int
remaining_ms(TimestampTz deadline)
{
	long		secs;
	int			usecs;
	long		ms;

	if (GetCurrentTimestamp() >= deadline)
		return 1;
	TimestampDifference(GetCurrentTimestamp(), deadline, &secs, &usecs);
	ms = secs * 1000L + usecs / 1000;
	return ms < 1 ? 1 : (int) Min(ms, 3600000L);
}

/* The lock modes that conflict with the lock a step takes (for naming who is in the way). */
#define LOCK_MODES_AGAINST_SHARE \
	"'RowExclusiveLock', 'ShareUpdateExclusiveLock', 'ShareRowExclusiveLock', " \
	"'ExclusiveLock', 'AccessExclusiveLock'"
#define LOCK_MODES_AGAINST_SHARE_ROW_EXCLUSIVE \
	"'RowExclusiveLock', 'ShareUpdateExclusiveLock', 'ShareLock', " \
	"'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'"
#define LOCK_MODES_ALL \
	"'AccessShareLock', 'RowShareLock', 'RowExclusiveLock', 'ShareUpdateExclusiveLock', " \
	"'ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'"

/*
 * The statement that locks the parents of the tables of the move and, when
 * "with_partitions", the partitions of the moving bucket (see the switch for why
 * both).  It never waits for the lock: whoever holds a conflicting one makes it
 * fail at once, and the caller decides how long to try again (try_lock_phase).
 */
static char *
lock_statement(List *tables, bool with_partitions, const char *mode)
{
	StringInfoData buf;
	ListCell   *lc;
	bool		first = true;

	initStringInfo(&buf);
	appendStringInfoString(&buf, "LOCK TABLE ");
	foreach(lc, tables)
	{
		MoveTable  *t = (MoveTable *) lfirst(lc);

		appendStringInfo(&buf, "%sONLY %s", first ? "" : ", ", t->qualified);
		if (with_partitions)
			appendStringInfo(&buf, ", ONLY %s", t->partition);
		first = false;
	}
	appendStringInfo(&buf, " IN %s MODE NOWAIT", mode);
	return buf.data;
}

/*
 * A participant of the switch: a node whose tables are locked and whose bucket
 * partition is attached or detached.  When the node is this one, the work is done
 * in this transaction (the coordinator's): its partitions then change in the same
 * transaction as its catalog, which is what lets a statement of this node trust
 * both (design/shard-phase4.md, "The map version rule").  A session of this
 * backend to its own node would commit its part before this transaction does, and
 * the node would show the new catalog with the old partitions in between.
 */
typedef struct Part
{
	KsConn	   *kc;				/* NULL for this node */
	bool		local;
	const char *label;			/* "source" or "target", for messages */
	const char *host;			/* of the node, to find the blockers of a lock */
	int			port;
} Part;

static void
part_exec(Part *p, const char *sql)
{
	if (p->local)
	{
		if (SPI_connect() != SPI_OK_CONNECT)
			elog(ERROR, "SPI_connect failed");
		if (SPI_execute(sql, false, 0) < 0)
			elog(ERROR, "statement failed on this node: %s", sql);
		SPI_finish();
	}
	else
	{
		PGresult   *res = kingres_shard_exec(p->kc, sql);

		PQclear(res);
	}
}

/*
 * One try to take locks on a participant without waiting for any of them
 * (kingres.internal_try_lock runs the LOCK TABLE ... NOWAIT in a subtransaction,
 * so that a refusal leaves nothing taken and the transaction usable).
 */
static bool
part_try_lock(Part *p, const char *lock_sql)
{
	char	   *sql = psprintf("SELECT " KINGRES_SHARD_SCHEMA ".internal_try_lock(%s)",
							   quote_literal_cstr(lock_sql));
	bool		got;

	if (p->local)
	{
		bool		isnull;

		if (SPI_connect() != SPI_OK_CONNECT)
			elog(ERROR, "SPI_connect failed");
		if (SPI_execute(sql, false, 0) != SPI_OK_SELECT || SPI_processed != 1)
			elog(ERROR, "could not try a lock on this node");
		got = DatumGetBool(SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1, &isnull));
		SPI_finish();
	}
	else
	{
		PGresult   *res = kingres_shard_exec(p->kc, sql);

		got = (PQntuples(res) == 1 && PQgetvalue(res, 0, 0)[0] == 't');
		PQclear(res);
	}
	return got;
}

/*
 * The gate of a participant (kingres_shard.serializable_across_groups = enforce, issue 99, ADR 0085): the cut-over of a bucket
 * move changes where rows live, so it is a cross-group transaction of the mode.  It takes the gate of the group exclusively,
 * without queueing, for at most budget_ms (a cross-group transaction on the group that is still running ends by itself or
 * the attempt gives up and the move backs off, like for any other lock), and counts itself in the epoch of the gate, so that
 * a cross-group transaction whose snapshot is older than the commit of the switch fails with 40001 when it reaches the group.
 * The gate is held to the end of the switch transaction (its two-phase commit).
 */
/*
 * One try, without waiting, for the gate of a participant (the lock only: the bump is made by part_gate_enter once both gates are held).
 */
static bool
part_gate_try(Part *p)
{
	return part_try_lock(p, "LOCK TABLE " KINGRES_SHARD_SCHEMA ".xg_gate_lock IN EXCLUSIVE MODE NOWAIT");
}

static void
part_gate_enter(Part *p)
{
	part_exec(p, "SELECT " KINGRES_SHARD_SCHEMA ".xg_enter()");
}

/*
 * Both gates, the first one named first.  The first is polled for while nothing is held; once it is held, the second is tried once, and if it
 * is not free the attempt gives up at once (nothing stays held: the abort of the attempt releases the gate), instead of keeping the first
 * gate while it polls for the second (review round 2, R2-4).  The move backs off and tries again, like for any other lock.
 */
static void
part_gate_pair(Part *first, Part *second, int budget_ms)
{
	TimestampTz until = TimestampTzPlusMilliseconds(GetCurrentTimestamp(), budget_ms);
	long		pause_us = 2000;

	while (!part_gate_try(first))
	{
		if (GetCurrentTimestamp() >= until)
			ereport(ERROR,
					(errcode(ERRCODE_LOCK_NOT_AVAILABLE),
					 errmsg("could not get the gate of the shard group of the %s node within %d ms", first->label, budget_ms),
					 errhint("A cross-group SERIALIZABLE transaction holds it; the move is tried again.")));
		CHECK_FOR_INTERRUPTS();
		pg_usleep(pause_us);
		pause_us = Min(pause_us * 2, 50000L);
	}
	if (!part_gate_try(second))
		ereport(ERROR,
				(errcode(ERRCODE_LOCK_NOT_AVAILABLE),
				 errmsg("could not get the gate of the shard group of the %s node, and the gate of the %s node is released", second->label, first->label),
				 errhint("A cross-group SERIALIZABLE transaction holds it; the move is tried again.")));
	part_gate_enter(first);
	part_gate_enter(second);
}

/*
 * The backends that hold a lock on one of the tables in a mode that conflicts
 * with the requested one, as "pid 123, pid 456" (empty when there are none), and,
 * when min_age_ms is not zero, only those whose transaction has been open for
 * longer than that.  Asked from a session of its own: the switch's session is in
 * the middle of a transaction, and its own locks (taken earlier in the attempt)
 * must not be named.
 */
static char *
lock_holders(Part *p, List *tables, bool with_partitions, const char *conflicting_modes,
			 int min_age_ms)
{
	StringInfoData rels;
	ListCell   *lc;
	char	   *sql;
	PGresult   *res;
	char	   *result;
	int			mypid = p->local ? MyProcPid : PQbackendPID(p->kc->conn);

	initStringInfo(&rels);
	foreach(lc, tables)
	{
		MoveTable  *t = (MoveTable *) lfirst(lc);

		appendStringInfo(&rels, "%s%s::pg_catalog.regclass", rels.len > 0 ? ", " : "",
						 quote_literal_cstr(t->qualified));
		if (with_partitions)
			appendStringInfo(&rels, ", %s::pg_catalog.regclass", quote_literal_cstr(t->partition));
	}
	sql = psprintf("SELECT coalesce(pg_catalog.string_agg(DISTINCT 'pid ' OPERATOR(pg_catalog.||) l.pid::pg_catalog.text, ', '), '') "
				   "FROM pg_catalog.pg_locks l "
				   "JOIN pg_catalog.pg_stat_activity a ON a.pid OPERATOR(pg_catalog.=) l.pid "
				   "WHERE l.locktype OPERATOR(pg_catalog.=) 'relation' AND l.granted "
				   "AND l.pid OPERATOR(pg_catalog.<>) %d "
				   "AND l.database OPERATOR(pg_catalog.=) (SELECT oid FROM pg_catalog.pg_database WHERE datname OPERATOR(pg_catalog.=) pg_catalog.current_database()) "
				   "AND l.relation OPERATOR(pg_catalog.=) ANY (ARRAY[%s]::pg_catalog.oid[]) "
				   "AND l.mode OPERATOR(pg_catalog.=) ANY (ARRAY[%s]) "
				   "AND a.xact_start OPERATOR(pg_catalog.<) (pg_catalog.clock_timestamp() OPERATOR(pg_catalog.-) pg_catalog.make_interval(secs => %d / 1000.0))",
				   mypid, rels.data, conflicting_modes, min_age_ms);
	res = ctl_must(p->host, p->port, sql, 5000);
	result = pstrdup(PQgetvalue(res, 0, 0));
	PQclear(res);
	return result;
}

/*
 * The probe that opens an attempt, holding nothing: is a transaction that has been
 * open for longer than a try is going to last keeping a table of the move in the
 * way?  Such a transaction (a long writer, a report) will not be gone within the
 * budget of this attempt, so the attempt is not made: nothing is locked, nobody
 * waits, and the move backs off.  A short statement is not a reason to give up;
 * try_lock_phase gets past it.
 */
static void
refuse_long_holders(Part *p, List *tables, bool with_partitions, const char *mode,
					const char *conflicting_modes, int budget_ms)
{
	char	   *who = lock_holders(p, tables, with_partitions, conflicting_modes, budget_ms);

	if (who[0] != '\0')
		ereport(ERROR,
				(errcode(ERRCODE_LOCK_NOT_AVAILABLE),
				 errmsg("a transaction that has been open for more than %d ms holds the tables of the bucket on the %s node in a mode that conflicts with %s: %s",
						budget_ms, p->label, mode, who),
				 errhint("The move waits for it to end and tries again.")));
}

/*
 * Take the locks of one phase on a participant, trying again for at most
 * budget_ms and never queueing for them.  A queued request is what stalls the
 * application: every later statement that needs a conflicting lock on the same
 * table waits behind it, for as long as the request waits, and a long transaction
 * of another session can keep it waiting for ever (review finding S4-04).  Trying
 * and giving up leaves the table as it was.  When the budget is spent the attempt
 * fails with lock_not_available (the move goes back to catching up, backs off and
 * tries again, up to its limit) and the message names the sessions in the way.
 */
static void
try_lock_phase(Part *p, List *tables, bool with_partitions, const char *mode,
			   const char *conflicting_modes, int budget_ms)
{
	char	   *sql = lock_statement(tables, with_partitions, mode);
	TimestampTz until = TimestampTzPlusMilliseconds(GetCurrentTimestamp(), budget_ms);
	long		pause_us = 2000;

	for (;;)
	{
		if (part_try_lock(p, sql))
			return;
		if (GetCurrentTimestamp() >= until)
			break;
		CHECK_FOR_INTERRUPTS();
		pg_usleep(pause_us);
		pause_us = Min(pause_us * 2, 50000L);
	}
	{
		char	   *who = lock_holders(p, tables, with_partitions, conflicting_modes, 0);

		ereport(ERROR,
				(errcode(ERRCODE_LOCK_NOT_AVAILABLE),
				 errmsg("could not get the %s lock on the tables of the bucket on the %s node within %d ms%s%s",
						mode, p->label, budget_ms, who[0] != '\0' ? ", held by " : "", who),
				 errhint("A transaction that holds a table of the colocation group (a writer, or for the exclusive step a reader) keeps the move out; it is tried again.")));
	}
}

/*
 * The settings of the transaction on a participant of the switch: how long it
 * may wait for a lock (the switch gives up and the move goes back to catching
 * up), and a short deadlock timeout so that if this session is part of a
 * deadlock it is the one that finds it and fails, never an application
 * transaction.
 */
static Part
part_begin(const char *label, const char *host, int port, bool local, TimestampTz deadline, int lock_ms)
{
	Part		p;
	char	   *sql;

	p.local = local;
	p.kc = NULL;
	p.label = label;
	p.host = host;
	p.port = port;
	if (p.local)
	{
		sql = psprintf("SET LOCAL lock_timeout = '%dms'; SET LOCAL deadlock_timeout = '100ms'",
					   Min(lock_ms, remaining_ms(deadline)));
		part_exec(&p, sql);
		return p;
	}
	p.kc = kingres_shard_get_conn(host, port, false, NULL);
	kingres_shard_begin_write_xact(p.kc);
	if (kingres_shard_fault_spec()[0] != '\0')
	{
		sql = psprintf("SET LOCAL kingres_shard.fault_injection = %s",
					   quote_literal_cstr(kingres_shard_fault_spec()));
		part_exec(&p, sql);
	}
	sql = psprintf("SET LOCAL lock_timeout = '%dms'; SET LOCAL statement_timeout = '%dms'; "
				   "SET LOCAL deadlock_timeout = '100ms'",
				   Min(lock_ms, remaining_ms(deadline)), remaining_ms(deadline));
	part_exec(&p, sql);
	return p;
}

/*
 * kingres.internal_switch_bucket(move_id bigint, switch_timeout_ms int,
 *								   cleanup_delay_s int) returns void
 */
Datum
kingres_internal_switch_bucket(PG_FUNCTION_ARGS)
{
	int64		move_id = PG_GETARG_INT64(0);
	int			switch_ms = PG_GETARG_INT32(1);
	int			cleanup_delay = PG_GETARG_INT32(2);
	MemoryContext callercxt = CurrentMemoryContext;
	TimestampTz deadline;
	Oid			argtypes[3];
	Datum		values[3];
	bool		isnull;
	int			colocation_id;
	int			bucket;
	int			source_group;
	int			target_group;
	int			bucket_count;
	bool		is_schema = false;	/* the group holds a distributed schema (phase 11): tables in place, no partitions */
	char	   *phase;
	List	   *tables = NIL;
	const KsNode *src;
	const KsNode *tgt;
	char	   *srchost;
	char	   *tgthost;
	int			srcport;
	int			tgtport;
	bool		src_local;
	bool		tgt_local;
	Part		S;
	Part		T;
	PGresult   *res;
	char	   *sql;
	int64		seq;
	uint64		i;
	ListCell   *lc;
	int			ord;
	int			lock_ms;

	require_superuser("kingres.internal_switch_bucket()");
	kingres_shard_fault_set_scope("switch");
	kingres_shard_lock_catalog();
	kingres_shard_require_map_group();

	/* 1. The move and its tables, read under the cluster lock. */
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	argtypes[0] = INT8OID;
	values[0] = Int64GetDatum(move_id);
	if (SPI_execute_with_args("SELECT colocation_id, bucket, source_group, target_group, phase "
							  "FROM " KINGRES_SHARD_SCHEMA ".bucket_move WHERE move_id OPERATOR(pg_catalog.=) $1 FOR NO KEY UPDATE",
							  1, argtypes, values, NULL, false, 0) != SPI_OK_SELECT ||
		SPI_processed != 1)
		ereport(ERROR,
				(errcode(ERRCODE_UNDEFINED_OBJECT),
				 errmsg("bucket move " INT64_FORMAT " does not exist", move_id)));
	colocation_id = DatumGetInt32(SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1, &isnull));
	bucket = DatumGetInt32(SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 2, &isnull));
	source_group = DatumGetInt32(SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 3, &isnull));
	target_group = DatumGetInt32(SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 4, &isnull));
	phase = MemoryContextStrdup(callercxt, SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 5));
	if (strcmp(phase, "switching") != 0)
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
				 errmsg("bucket move " INT64_FORMAT " is in phase \"%s\", not \"switching\"", move_id, phase)));

	argtypes[0] = INT4OID;
	argtypes[1] = INT4OID;
	values[0] = Int32GetDatum(colocation_id);
	values[1] = Int32GetDatum(bucket);
	if (SPI_execute_with_args("SELECT group_id, state FROM " KINGRES_SHARD_SCHEMA ".bucket_map "
							  "WHERE colocation_id OPERATOR(pg_catalog.=) $1 AND bucket OPERATOR(pg_catalog.=) $2",
							  2, argtypes, values, NULL, true, 0) != SPI_OK_SELECT ||
		SPI_processed != 1 ||
		DatumGetInt32(SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1, &isnull)) != source_group ||
		strcmp(SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 2), "moving") != 0)
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
				 errmsg("bucket %d of colocation group %d is not moving from group %d",
						bucket, colocation_id, source_group)));

	argtypes[0] = INT4OID;
	values[0] = Int32GetDatum(colocation_id);
	if (SPI_execute_with_args("SELECT bucket_count, kind FROM " KINGRES_SHARD_SCHEMA ".colocation "
							  "WHERE colocation_id OPERATOR(pg_catalog.=) $1",
							  1, argtypes, values, NULL, true, 0) != SPI_OK_SELECT || SPI_processed != 1)
		elog(ERROR, "colocation group %d does not exist", colocation_id);
	bucket_count = DatumGetInt32(SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1, &isnull));
	is_schema = (strcmp(SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 2), "schema") == 0);
	/* the modulus of the bucket: the bucket count today, a modulus of its own when buckets can be split */
	{
		const KsColocation *co = kingres_shard_lookup_colocation(colocation_id);

		if (co != NULL)
			bucket_count = kingres_shard_bucket_modulus(co, bucket);
	}

	if (SPI_execute_with_args(is_schema ?
							  "SELECT schema_name, table_name FROM " KINGRES_SHARD_SCHEMA ".internal_schema_move_tables($1) ORDER BY ord" :
							  "SELECT schema_name, table_name FROM " KINGRES_SHARD_SCHEMA ".internal_move_tables($1) ORDER BY ord",
							  1, argtypes, values, NULL, true, 0) != SPI_OK_SELECT || SPI_processed == 0)
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
				 errmsg("colocation group %d has no distributed table", colocation_id)));
	for (i = 0; i < SPI_processed; i++)
	{
		MemoryContext old = MemoryContextSwitchTo(callercxt);
		MoveTable  *t = palloc(sizeof(MoveTable));
		char	   *nsp = SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 1);
		char	   *rel = SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 2);

		t->qualified = psprintf("%s.%s", quote_identifier(nsp), quote_identifier(rel));
		t->partition = psprintf("%s.%s", quote_identifier(nsp),
								quote_identifier(psprintf("%s_b%04d", rel, bucket)));
		tables = lappend(tables, t);
		MemoryContextSwitchTo(old);
	}
	SPI_finish();

	src = kingres_shard_group_primary(source_group);
	tgt = kingres_shard_group_primary(target_group);
	if (src == NULL || tgt == NULL || !src->is_active || !tgt->is_active)
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
				 errmsg("shard group %d or %d has no active primary", source_group, target_group)));
	srchost = pstrdup(src->host);
	srcport = src->port;
	tgthost = pstrdup(tgt->host);
	tgtport = tgt->port;
	src_local = (src->node_id == kingres_shard_catalog()->local_node_id);
	tgt_local = (tgt->node_id == kingres_shard_catalog()->local_node_id);

	deadline = TimestampTzPlusMilliseconds(GetCurrentTimestamp(), switch_ms);

	/*
	 * Each lock is tried for much less than the whole attempt, and never queued
	 * for (try_lock_phase): a queued request stalls every later statement that
	 * needs a conflicting lock on the same table, and the writers of one node that
	 * wait for the lock on the other (they hold their own node's lock while they
	 * wait) together with this transaction form a cycle that no node can see.  A
	 * lock that cannot be had within the budget abandons the attempt, nothing
	 * stays held, and the move backs off and tries again, up to its limit
	 * (kingres.move_bucket).
	 */
	lock_ms = Max(200, switch_ms / 10);

	/*
	 * 1b. Both participants begin their transaction, and the attempt looks first,
	 * holding nothing, whether a transaction that has been open for longer than the
	 * attempt will try (a long writer or reader of any bucket of the tables) is in
	 * the way: it is found here, before any lock is taken, so that the attempt costs
	 * the application nothing when the move cannot succeed.  Short statements are no
	 * reason to give up: the lock phases below get past them.
	 */
	T = part_begin("target", tgthost, tgtport, tgt_local, deadline, lock_ms);
	S = part_begin("source", srchost, srcport, src_local, deadline, lock_ms);
	/*
	 * 1a. The participants' gates first, the lower group first (the order every cross-group transaction takes
	 * them in), before any table lock: a cross-group transaction holds its gates and then waits for table locks, never the
	 * other way round.
	 */
	/* whatever the mode of this session: the mode is per database and per role, the gates are in every node of 0.15 (internal_check_node_versions), and a free gate costs one lock and one bump */
	{
		if (source_group < target_group)
			part_gate_pair(&S, &T, lock_ms);
		else
			part_gate_pair(&T, &S, lock_ms);
	}
	refuse_long_holders(&S, tables, !is_schema, is_schema ? "SHARE" : "ACCESS EXCLUSIVE", is_schema ? LOCK_MODES_AGAINST_SHARE : LOCK_MODES_ALL, lock_ms);
	refuse_long_holders(&T, tables, false, "SHARE ROW EXCLUSIVE", LOCK_MODES_AGAINST_SHARE_ROW_EXCLUSIVE, lock_ms);

	/*
	 * The target first: a lock on the parents of the tables that the attach
	 * needs anyway (attaching a table with a foreign key locks the referenced
	 * table in SHARE ROW EXCLUSIVE).  Taken now, before anything on the source is
	 * locked, it waits only for statements that finish by themselves; taken at
	 * the attach it would wait for a statement of this node that is itself
	 * waiting for the lock on the source, which nothing detects.  From here to the
	 * commit the writers of the tables wait on the target too.
	 */
	try_lock_phase(&T, tables, false, "SHARE ROW EXCLUSIVE", LOCK_MODES_AGAINST_SHARE_ROW_EXCLUSIVE, lock_ms);

	/*
	 * 2. The source: lock the parents of the tables and the partitions of the
	 * moving bucket.  Writers of the group's tables on this node wait here, readers
	 * go on; every transaction that wrote the bucket before has finished when the
	 * locks are granted.  The parents are what makes the detach below possible
	 * without a deadlock: a writer that is queued for a partition holds a lock on
	 * its parent, which the detach needs exclusively.  The partitions are what
	 * covers a write that goes straight into the partition (a table owner can
	 * write it; the parent is not touched, so its lock does not wait for the
	 * writer): ROW EXCLUSIVE on the partition conflicts with SHARE, so no such
	 * write is running when the marker below is committed, and none can start
	 * before the commit of the switch (review finding S4-03).
	 */
	try_lock_phase(&S, tables, !is_schema, "SHARE", LOCK_MODES_AGAINST_SHARE, lock_ms);
	kingres_shard_fault_point("move_switch_after_lock");

	/*
	 * 3. The proof that the copy has everything: a marker row committed on the
	 * source after the lock is replicated after every transaction that wrote
	 * the bucket before it; when it is on the target, so are they.
	 */
	sql = psprintf("INSERT INTO " KINGRES_SHARD_SCHEMA ".move_marker (move_id, seq) "
				   "VALUES (" INT64_FORMAT ", (extract(epoch FROM pg_catalog.clock_timestamp()) * 1000000)::pg_catalog.int8) "
				   "RETURNING seq", move_id);
	res = ctl_must(srchost, srcport, sql, remaining_ms(deadline));
	seq = pg_strtoint64(PQgetvalue(res, 0, 0));
	PQclear(res);
	kingres_shard_fault_point("move_switch_after_marker");
	sql = psprintf("SELECT 1 FROM " KINGRES_SHARD_SCHEMA ".move_marker "
				   "WHERE move_id OPERATOR(pg_catalog.=) " INT64_FORMAT " AND seq OPERATOR(pg_catalog.=) " INT64_FORMAT,
				   move_id, seq);
	for (;;)
	{
		bool		seen;

		res = ctl_must(tgthost, tgtport, sql, remaining_ms(deadline));
		seen = PQntuples(res) > 0;
		PQclear(res);
		if (seen)
			break;
		if (GetCurrentTimestamp() >= deadline)
			ereport(ERROR,
					(errcode(ERRCODE_KINGRES_SWITCH_TIMEOUT),
					 errmsg("the copy of bucket %d did not replay up to the switch point within %d ms",
							bucket, switch_ms),
					 errhint("The move returns to catching up and tries again.")));
		CHECK_FOR_INTERRUPTS();
		pg_usleep(10000L);
	}

	/*
	 * 4. The target: attach the copies, the referenced tables first.  The locks
	 * the attach needs are held since step 1b.  A reader that straddles the switch
	 * is caught by the map version rule instead of by a lock (dist_scan.c: every
	 * fragment compares the version of its node with its origin's after it holds
	 * its locks).
	 */
	if (is_schema)
	{
		/*
		 * A distributed schema moves in place: nothing is attached or detached (the target has the tables, empty, and the
		 * copy filled them).  The state of the sequences of the schema is not replicated: it is read on the source under the
		 * lock, so that no write to a table of the schema is running, and set on the target in this transaction, so that the
		 * first nextval of the new owner is greater than anything the old one handed out (design/shard-phase11.md 7.5, 9.4).
		 */
		/* the pin of a ledger table holds for the whole move: asked again under the lock of the switch (a ledger_enable that ran during the copy is seen here) */
		sql = psprintf("SELECT " KINGRES_SHARD_SCHEMA ".internal_schema_pinned(%d)", colocation_id);
		res = ctl_must(srchost, srcport, sql, remaining_ms(deadline));
		if (PQntuples(res) == 1 && !PQgetisnull(res, 0, 0))
		{
			char	   *why = pstrdup(PQgetvalue(res, 0, 0));

			PQclear(res);
			ereport(ERROR,
					(errcode(ERRCODE_KINGRES_SCHEMA_PINNED),
					 errmsg("the schema cannot move any more: %s", why)));
		}
		PQclear(res);
		/* the target is still a shell for the catalog: the statements of this step are the extension's own, not routed */
		part_exec(&T, "SET LOCAL kingres_shard.enable_routing = off");
		sql = psprintf("SELECT pg_catalog.format('SELECT pg_catalog.setval(%%L, %%s, %%s)', q.seq, q.last_value, q.is_called::pg_catalog.text) "
					   "FROM " KINGRES_SHARD_SCHEMA ".internal_schema_sequence_state(%d) q", colocation_id);
		res = ctl_must(srchost, srcport, sql, remaining_ms(deadline));
		for (i = 0; i < (uint64) PQntuples(res); i++)
			part_exec(&T, PQgetvalue(res, (int) i, 0));
		PQclear(res);
		kingres_shard_fault_point("move_switch_after_attach");
	}
	else
	foreach(lc, tables)
	{
		MoveTable  *t = (MoveTable *) lfirst(lc);

		sql = psprintf("SELECT " KINGRES_SHARD_SCHEMA ".internal_attach_bucket(%s::pg_catalog.regclass, %d, %d)",
					   quote_literal_cstr(t->qualified), bucket, bucket_count);
		part_exec(&T, sql);
	}
	if (!is_schema)
		kingres_shard_fault_point("move_switch_after_attach");

	/*
	 * 5. The source: detach, the referencing tables first.  The detach needs the
	 * parents and the partitions exclusively.  Asked for with the DETACH itself it
	 * would queue behind whatever reads the tables, and every statement that comes
	 * after it would queue behind it (review finding S4-04); so the exclusive locks
	 * are tried for here, without queueing, while only the writers wait (they have
	 * since the SHARE lock), and the DETACH then finds them held.
	 */
	if (!is_schema)
		try_lock_phase(&S, tables, true, "ACCESS EXCLUSIVE", LOCK_MODES_ALL, lock_ms);
	ord = is_schema ? 0 : list_length(tables);
	for (i = ord; i > 0; i--)
	{
		MoveTable  *t = (MoveTable *) list_nth(tables, i - 1);

		sql = psprintf("SELECT " KINGRES_SHARD_SCHEMA ".internal_detach_bucket(%s::pg_catalog.regclass, %d, 'orphan_" INT64_FORMAT "_%d')",
					   quote_literal_cstr(t->qualified), bucket, move_id, (int) i);
		part_exec(&S, sql);
	}
	if (!is_schema)
		kingres_shard_fault_point("move_switch_after_detach");

	/* 6. The map, on this node and, through the synchronization, on every other. */
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	argtypes[0] = INT4OID;
	argtypes[1] = INT4OID;
	argtypes[2] = INT4OID;
	values[0] = Int32GetDatum(colocation_id);
	values[1] = Int32GetDatum(target_group);
	values[2] = Int32GetDatum(bucket);
	if (SPI_execute_with_args("UPDATE " KINGRES_SHARD_SCHEMA ".bucket_map SET group_id = $2, state = 'active' "
							  "WHERE colocation_id OPERATOR(pg_catalog.=) $1 AND bucket OPERATOR(pg_catalog.=) $3",
							  3, argtypes, values, NULL, false, 0) != SPI_OK_UPDATE)
		elog(ERROR, "could not update the bucket map");
	/*
	 * The epoch of the group: it counts the switches, in the transaction that changes the
	 * partitions, and goes into the placement hash that a scan compares before and after it
	 * starts (review finding S4-01: a bucket that moves away and comes back restores the
	 * placement, never the epoch).
	 */
	argtypes[0] = INT4OID;
	values[0] = Int32GetDatum(colocation_id);
	if (SPI_execute_with_args("UPDATE " KINGRES_SHARD_SCHEMA ".colocation SET placement_epoch = placement_epoch OPERATOR(pg_catalog.+) 1 "
							  "WHERE colocation_id OPERATOR(pg_catalog.=) $1",
							  1, argtypes, values, NULL, false, 0) != SPI_OK_UPDATE)
		elog(ERROR, "could not raise the placement epoch");
	argtypes[0] = INT8OID;

	argtypes[1] = INT4OID;
	values[0] = Int64GetDatum(move_id);
	values[1] = Int32GetDatum(cleanup_delay);
	if (SPI_execute_with_args("UPDATE " KINGRES_SHARD_SCHEMA ".bucket_move SET phase = 'cleaning', detail = NULL, "
							  "updated_at = pg_catalog.clock_timestamp(), "
							  "cleanup_after = pg_catalog.clock_timestamp() OPERATOR(pg_catalog.+) pg_catalog.make_interval(secs => $2) "
							  "WHERE move_id OPERATOR(pg_catalog.=) $1",
							  2, argtypes, values, NULL, false, 0) != SPI_OK_UPDATE)
		elog(ERROR, "could not update the bucket move");
	SPI_finish();
	kingres_shard_sync_catalog_internal();
	kingres_shard_fault_point("move_switch_after_local");

	PG_RETURN_VOID();
}

/* ---------------------------------------------------------------------------
 * Attach and detach of one bucket partition
 * ---------------------------------------------------------------------------
 */

/* Run one statement through SPI; errors are raised. */
static void
spi_stmt(const char *sql)
{
	if (SPI_execute(sql, false, 0) < 0)
		elog(ERROR, "statement failed: %s", sql);
}

/* The distributed table that a regclass argument must be, and its names. */
static const KsDistTable *
move_parent(Oid parent, char **nsp, char **rel, char **part, int bucket)
{
	const KsDistTable *dt = kingres_shard_lookup_dist_table(parent);

	if (dt == NULL || dt->is_reference)
		ereport(ERROR,
				(errcode(ERRCODE_WRONG_OBJECT_TYPE),
				 errmsg("\"%s\" is not a distributed table", get_rel_name(parent))));
	*nsp = pstrdup(get_namespace_name(get_rel_namespace(parent)));
	*rel = pstrdup(get_rel_name(parent));
	*part = psprintf("%s_b%04d", *rel, bucket);
	return dt;
}

/*
 * kingres.internal_attach_bucket(parent regclass, bucket int, bucket_count int)
 * (the third argument is the modulus of the bucket: see kingres_shard_bucket_modulus())
 *
 * Attach the standalone table <parent>_b<bbbb> as the partition of the bucket.
 */
Datum
kingres_internal_attach_bucket(PG_FUNCTION_ARGS)
{
	Oid			parent = PG_GETARG_OID(0);
	int			bucket = PG_GETARG_INT32(1);
	int			bucket_count = PG_GETARG_INT32(2);
	char	   *nsp;
	char	   *rel;
	char	   *part;
	StringInfoData sql;

	require_superuser("kingres.internal_attach_bucket()");
	(void) move_parent(parent, &nsp, &rel, &part, bucket);
	kingres_shard_fault_point("move_attach");

	initStringInfo(&sql);
	appendStringInfo(&sql, "ALTER TABLE %s.%s ATTACH PARTITION %s.%s FOR VALUES WITH (MODULUS %d, REMAINDER %d)",
					 quote_identifier(nsp), quote_identifier(rel),
					 quote_identifier(nsp), quote_identifier(part),
					 bucket_count, bucket);
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	kingres_shard_internal_ddl_enter();
	PG_TRY();
	{
		spi_stmt(sql.data);
		/*
		 * The check that spared the validation scan has done its work.  The
		 * table is a bucket partition now, so this statement is one for the
		 * hook to leave alone as well.
		 */
		resetStringInfo(&sql);
		appendStringInfo(&sql, "ALTER TABLE %s.%s DROP CONSTRAINT IF EXISTS ks_bucket_check",
						 quote_identifier(nsp), quote_identifier(part));
		spi_stmt(sql.data);
	}
	PG_FINALLY();
	{
		kingres_shard_internal_ddl_leave();
	}
	PG_END_TRY();
	SPI_finish();
	PG_RETURN_VOID();
}

/*
 * kingres.internal_ddl(sql text)
 *
 * Run one statement as the extension's own DDL: the utility hook that refuses a statement on a distributed table (and on its bucket
 * partitions) that would change one node only lets it pass.  The split of a bucket creates its capture triggers on the bucket partition
 * of the owning node this way.  Superusers only; one statement.
 */
Datum
kingres_internal_ddl(PG_FUNCTION_ARGS)
{
	char	   *sql = text_to_cstring(PG_GETARG_TEXT_PP(0));

	require_superuser("kingres.internal_ddl()");
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	kingres_shard_internal_ddl_enter();
	PG_TRY();
	{
		spi_stmt(sql);
	}
	PG_FINALLY();
	{
		kingres_shard_internal_ddl_leave();
	}
	PG_END_TRY();
	SPI_finish();
	PG_RETURN_VOID();
}

/*
 * kingres.internal_detach_bucket(parent regclass, bucket int, orphan text)
 *
 * Detach the partition of the bucket and turn it into the orphan table
 * kingres.<orphan>.  The foreign keys that the table kept are dropped: they
 * would still make the referenced tables look for rows in it.
 */
Datum
kingres_internal_detach_bucket(PG_FUNCTION_ARGS)
{
	Oid			parent = PG_GETARG_OID(0);
	int			bucket = PG_GETARG_INT32(1);
	char	   *orphan = text_to_cstring(PG_GETARG_TEXT_PP(2));
	char	   *nsp;
	char	   *rel;
	char	   *part;
	StringInfoData sql;
	Oid			partoid;
	uint64		i;
	List	   *fks = NIL;
	ListCell   *lc;

	require_superuser("kingres.internal_detach_bucket()");
	(void) move_parent(parent, &nsp, &rel, &part, bucket);
	kingres_shard_fault_point("move_detach");

	initStringInfo(&sql);
	appendStringInfo(&sql, "ALTER TABLE %s.%s DETACH PARTITION %s.%s",
					 quote_identifier(nsp), quote_identifier(rel),
					 quote_identifier(nsp), quote_identifier(part));
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	kingres_shard_internal_ddl_enter();
	PG_TRY();
	{
		spi_stmt(sql.data);
	}
	PG_FINALLY();
	{
		kingres_shard_internal_ddl_leave();
	}
	PG_END_TRY();

	partoid = get_relname_relid(part, get_rel_namespace(parent));
	if (!OidIsValid(partoid))
		elog(ERROR, "could not find the detached partition \"%s\"", part);
	{
		Oid			argtypes[1] = {OIDOID};
		Datum		values[1];

		values[0] = ObjectIdGetDatum(partoid);
		if (SPI_execute_with_args("SELECT c.conname FROM pg_catalog.pg_constraint c "
								  "WHERE c.conrelid OPERATOR(pg_catalog.=) $1 AND c.contype OPERATOR(pg_catalog.=) 'f' "
								  "ORDER BY c.conname",
								  1, argtypes, values, NULL, true, 0) != SPI_OK_SELECT)
			elog(ERROR, "could not list the foreign keys of \"%s\"", part);
		for (i = 0; i < SPI_processed; i++)
			fks = lappend(fks, pstrdup(SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 1)));
	}
	foreach(lc, fks)
	{
		resetStringInfo(&sql);
		appendStringInfo(&sql, "ALTER TABLE %s.%s DROP CONSTRAINT IF EXISTS %s",
						 quote_identifier(nsp), quote_identifier(part),
						 quote_identifier((char *) lfirst(lc)));
		spi_stmt(sql.data);
	}

	/*
	 * A user-partitioned bucket partition: its leaves keep the names <partition>_bNNNN, which a bucket that
	 * comes back to this node needs again, and so do the names of their indexes.  They get names of the
	 * orphan and go to schema kingres with it; dropping the orphan drops them.
	 */
	{
		Oid			argtypes[1] = {OIDOID};
		Datum		values[1];
		List	   *leaves = NIL;
		int			li = 0;

		values[0] = ObjectIdGetDatum(partoid);
		if (SPI_execute_with_args("SELECT c.oid::pg_catalog.regclass::pg_catalog.text FROM pg_catalog.pg_inherits i "
								  "JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) i.inhrelid "
								  "WHERE i.inhparent OPERATOR(pg_catalog.=) $1 ORDER BY c.relname",
								  1, argtypes, values, NULL, true, 0) != SPI_OK_SELECT)
			elog(ERROR, "could not list the leaves of \"%s\"", part);
		for (i = 0; i < SPI_processed; i++)
			leaves = lappend(leaves, pstrdup(SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 1)));
		foreach(lc, leaves)
		{
			char	   *leaf = (char *) lfirst(lc);
			char	   *lname = psprintf("%s_l%d", orphan, ++li);
			List	   *lidx = NIL;
			ListCell   *lc2;
			int			k = 0;
			Oid			leafoid;

			resetStringInfo(&sql);
			appendStringInfo(&sql, "SELECT %s::pg_catalog.regclass::pg_catalog.oid", quote_literal_cstr(leaf));
			if (SPI_execute(sql.data, true, 1) != SPI_OK_SELECT || SPI_processed != 1)
				elog(ERROR, "could not find the leaf \"%s\"", leaf);
			{
				bool		isnull;

				leafoid = DatumGetObjectId(SPI_getbinval(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1, &isnull));
			}
			values[0] = ObjectIdGetDatum(leafoid);
			if (SPI_execute_with_args("SELECT i.indexrelid::pg_catalog.regclass::pg_catalog.text FROM pg_catalog.pg_index i "
									  "WHERE i.indrelid OPERATOR(pg_catalog.=) $1 ORDER BY i.indexrelid",
									  1, argtypes, values, NULL, true, 0) != SPI_OK_SELECT)
				elog(ERROR, "could not list the indexes of \"%s\"", leaf);
			for (i = 0; i < SPI_processed; i++)
				lidx = lappend(lidx, pstrdup(SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 1)));
			foreach(lc2, lidx)
			{
				resetStringInfo(&sql);
				appendStringInfo(&sql, "ALTER INDEX %s RENAME TO %s", (char *) lfirst(lc2),
								 quote_identifier(psprintf("%s_i%d", lname, ++k)));
				spi_stmt(sql.data);
			}
			resetStringInfo(&sql);
			appendStringInfo(&sql, "ALTER TABLE %s RENAME TO %s", leaf, quote_identifier(lname));
			spi_stmt(sql.data);
			resetStringInfo(&sql);
			appendStringInfo(&sql, "ALTER TABLE %s.%s SET SCHEMA " KINGRES_SHARD_SCHEMA,
							 quote_identifier(nsp), quote_identifier(lname));
			spi_stmt(sql.data);
			/* the leftover is the bootstrap superuser's from here on: the owner of the table must not be able to attach views, keys or triggers to what the extension drops later */
			resetStringInfo(&sql);
			appendStringInfo(&sql, "ALTER TABLE " KINGRES_SHARD_SCHEMA ".%s OWNER TO %s", quote_identifier(lname),
							 quote_identifier(GetUserNameFromId(BOOTSTRAP_SUPERUSERID, false)));
			spi_stmt(sql.data);
		}
	}

	/*
	 * Give the indexes (and with them the constraints they implement) names of
	 * the orphan.  The orphan moves to schema kingres below, where relation
	 * names are unique among tables and indexes: a bucket that leaves the same
	 * node twice before the first orphan has been dropped would otherwise meet
	 * the index names of the first one ("relation ..._pkey already exists").
	 * The orphan's own name carries the move id, so the new names cannot clash
	 * with those of another orphan.
	 */
	{
		Oid			argtypes[1] = {OIDOID};
		Datum		values[1];
		List	   *indexes = NIL;
		int			k = 0;

		values[0] = ObjectIdGetDatum(partoid);
		if (SPI_execute_with_args("SELECT i.indexrelid::pg_catalog.regclass::pg_catalog.text FROM pg_catalog.pg_index i "
								  "WHERE i.indrelid OPERATOR(pg_catalog.=) $1 ORDER BY i.indexrelid",
								  1, argtypes, values, NULL, true, 0) != SPI_OK_SELECT)
			elog(ERROR, "could not list the indexes of \"%s\"", part);
		for (i = 0; i < SPI_processed; i++)
			indexes = lappend(indexes, pstrdup(SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 1)));
		foreach(lc, indexes)
		{
			resetStringInfo(&sql);
			appendStringInfo(&sql, "ALTER INDEX %s RENAME TO %s",
							 (char *) lfirst(lc),
							 quote_identifier(psprintf("%s_i%d", orphan, ++k)));
			spi_stmt(sql.data);
		}
	}
	resetStringInfo(&sql);
	appendStringInfo(&sql, "ALTER TABLE %s.%s RENAME TO %s",
					 quote_identifier(nsp), quote_identifier(part), quote_identifier(orphan));
	spi_stmt(sql.data);
	resetStringInfo(&sql);
	appendStringInfo(&sql, "ALTER TABLE %s.%s SET SCHEMA " KINGRES_SHARD_SCHEMA,
					 quote_identifier(nsp), quote_identifier(orphan));
	spi_stmt(sql.data);
	/* the orphan is the bootstrap superuser's from here on (see the same for the leaves above) */
	resetStringInfo(&sql);
	appendStringInfo(&sql, "ALTER TABLE " KINGRES_SHARD_SCHEMA ".%s OWNER TO %s", quote_identifier(orphan),
					 quote_identifier(GetUserNameFromId(BOOTSTRAP_SUPERUSERID, false)));
	spi_stmt(sql.data);
	SPI_finish();
	PG_RETURN_VOID();
}

/* ---------------------------------------------------------------------------
 * The connection string of the subscription
 * ---------------------------------------------------------------------------
 */

/* A libpq connection string value: in single quotes, backslash and quote escaped. */
static void
append_conninfo_value(StringInfo buf, const char *key, const char *value)
{
	const char *p;

	appendStringInfo(buf, " %s='", key);
	for (p = value; *p; p++)
	{
		if (*p == '\'' || *p == '\\')
			appendStringInfoChar(buf, '\\');
		appendStringInfoChar(buf, *p);
	}
	appendStringInfoChar(buf, '\'');
}

/*
 * kingres.internal_subscription_conninfo(host text, port int) returns text
 */
Datum
kingres_internal_subscription_conninfo(PG_FUNCTION_ARGS)
{
	char	   *host = text_to_cstring(PG_GETARG_TEXT_PP(0));
	int			port = PG_GETARG_INT32(1);
	StringInfoData buf;
	char		portstr[16];
	char		timeoutstr[16];

	require_superuser("kingres.internal_subscription_conninfo()");
	snprintf(portstr, sizeof(portstr), "%d", port);
	snprintf(timeoutstr, sizeof(timeoutstr), "%d", kingres_shard_node_connect_timeout);
	initStringInfo(&buf);
	appendStringInfoString(&buf, "application_name=kingres_shard_move");
	append_conninfo_value(&buf, "host", host);
	append_conninfo_value(&buf, "port", portstr);
	append_conninfo_value(&buf, "dbname", get_database_name(MyDatabaseId));
	append_conninfo_value(&buf, "user", GetUserNameFromId(GetUserId(), false));
	append_conninfo_value(&buf, "connect_timeout", timeoutstr);
	/*
	 * The administrator's options (sslmode, sslcert, ...), as for every
	 * node-to-node connection; the setting cannot name a keyword used above.
	 */
	if (kingres_shard_node_conninfo != NULL && *kingres_shard_node_conninfo != '\0')
		appendStringInfo(&buf, " %s", kingres_shard_node_conninfo);
	PG_RETURN_TEXT_P(cstring_to_text(buf.data));
}
