/*-------------------------------------------------------------------------
 *
 * user_code.c
 *	  Functions of roles that are not superusers run as their owner while
 *	  the extension works.
 *
 * The calls run under SECURITY_RESTRICTED_OPERATION, wherever PostgreSQL makes
 * them.
 *
 * The extension works, for this purpose, inside a function of its schema, in
 * a session that another node opened, in its own background workers and in
 * the apply workers of its subscriptions.  Outside of that nothing changes.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/user_code.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/htup_details.h"
#include "access/xact.h"
#include "catalog/namespace.h"
#include "catalog/pg_proc.h"
#include "fmgr.h"
#include "miscadmin.h"
#include "postmaster/bgworker.h"
#include "replication/logicalworker.h"
#include "replication/worker_internal.h"
#include "utils/guc.h"
#include "utils/memutils.h"
#include "utils/syscache.h"

#include "forward_auth.h"
#include "kingres_shard.h"
#include "user_code.h"

/* What FHET_START did, for the FHET_END or FHET_ABORT that follows it. */
typedef struct KsCall
{
	bool		counted;		/* a function of the extension */
	bool		super;			/* ... entered with the rights of a superuser */
	FmgrInfo   *flinfo;			/* a function that user_code_call() stands for */
	PGFunction	real;
	Oid			owner;
} KsCall;

static needs_fmgr_hook_type prev_needs_fmgr_hook = NULL;
static fmgr_hook_type prev_fmgr_hook = NULL;

static KsCall *calls = NULL;
static int	ncalls = 0;
static int	maxcalls = 0;
static int	extension_depth = 0;	/* functions of the extension on the stack */
static int	superuser_depth = 0;	/* ... with the rights of a superuser */

static bool
extension_at_work(void)
{
	if (extension_depth > 0 || kingres_shard_forwarded)
		return true;
	if (MyBgworkerEntry != NULL &&
		strcmp(MyBgworkerEntry->bgw_library_name, "kingres_shard") == 0)
		return true;
	return IsLogicalWorker() && MySubscription != NULL &&
		strncmp(MySubscription->name, "ks_", 3) == 0;
}

/*
 * The calls that are meant: in a session of a superuser, or under a function of
 * the extension that has a superuser's rights.
 */
static bool
superuser_context(void)
{
	return superuser_arg(GetUserId()) || superuser_arg(GetOuterUserId()) ||
		superuser_depth > 0;
}

/*
 * Must a plan that is made now keep out of parallel workers?  A worker does not
 * see the functions of the extension on its leader's stack.  (In a forwarded
 * session it does not need to: the setting travels to the workers.)
 */
bool
kingres_shard_user_code_needs_leader(void)
{
	return !kingres_shard_forwarded && extension_at_work() && superuser_context();
}

/*
 * The owner of the function and whether it is one of the extension's schema;
 * false when there is no such function.
 */
static bool
function_facts(Oid fn_oid, Oid *owner, bool *ours)
{
	HeapTuple	tup;
	Form_pg_proc proc;
	Oid			nsp;

	tup = SearchSysCache1(PROCOID, ObjectIdGetDatum(fn_oid));
	if (!HeapTupleIsValid(tup))
		return false;
	proc = (Form_pg_proc) GETSTRUCT(tup);
	*owner = proc->proowner;
	nsp = proc->pronamespace;
	ReleaseSysCache(tup);
	*ours = nsp == get_namespace_oid(KINGRES_SHARD_SCHEMA, true) && superuser_arg(*owner);
	return true;
}

static bool
user_code_needs_fmgr_hook(Oid fn_oid)
{
	Oid			owner;
	bool		ours;

	if (prev_needs_fmgr_hook && prev_needs_fmgr_hook(fn_oid))
		return true;
	if (!IsTransactionState() || !function_facts(fn_oid, &owner, &ours))
		return false;
	if (ours)
		return true;			/* to know when the extension works */
	return !superuser_arg(owner) && extension_at_work() && superuser_context();
}

/*
 * user_code_call
 *
 * Stands in the FmgrInfo for a function of a role that is not a superuser, for
 * the time of one call.  The user, the restriction and the level of settings
 * are all inside what fmgr_security_definer() set up for a SECURITY DEFINER
 * function or one with a SET clause, so they end before its own do.  After an
 * error the end of the (sub)transaction restores them.
 */
static Datum
user_code_call(PG_FUNCTION_ARGS)
{
	KsCall		call;
	Datum		result;
	Oid			userid;
	int			sec;
	int			guc_nest;
	int			i;

	for (i = ncalls - 1; i >= 0; i--)
		if (calls[i].real != NULL && calls[i].flinfo == fcinfo->flinfo)
			break;
	if (i < 0)
		elog(ERROR, "a call of a function has no record of it");
	call = calls[i];			/* the array moves under nested calls */

	GetUserIdAndSecContext(&userid, &sec);
	guc_nest = NewGUCNestLevel();
	/* a SECURITY DEFINER function has its user already: only restrict */
	SetUserIdAndSecContext(superuser_arg(userid) ? call.owner : userid,
						   sec | SECURITY_LOCAL_USERID_CHANGE |
						   SECURITY_RESTRICTED_OPERATION);
	result = call.real(fcinfo);
	/* what the function set for the session goes with its user */
	AtEOXact_GUC(false, guc_nest);
	SetUserIdAndSecContext(userid, sec);
	return result;
}

static void
user_code_fmgr_hook(FmgrHookEventType event, FmgrInfo *flinfo, Datum *arg)
{
	if (event == FHET_START)
	{
		KsCall		call = {0};
		Oid			owner;
		bool		ours;

		if (ncalls >= maxcalls)
		{
			int			newmax = maxcalls == 0 ? 64 : maxcalls * 2;

			calls = calls == NULL ?
				MemoryContextAlloc(TopMemoryContext, newmax * sizeof(KsCall)) :
				repalloc(calls, newmax * sizeof(KsCall));
			maxcalls = newmax;
		}
		/* the hook before this one may raise: nothing of ours is pushed then */
		if (prev_fmgr_hook)
			prev_fmgr_hook(event, flinfo, arg);
		if (function_facts(flinfo->fn_oid, &owner, &ours))
		{
			if (ours)
			{
				call.counted = true;
				call.super = superuser_arg(GetUserId());
			}
			else if (!superuser_arg(owner) && extension_at_work())
			{
				int			sec;
				Oid			userid;

				GetUserIdAndSecContext(&userid, &sec);
				/*
				 * A superuser never runs it; anyone else in a superuser's
				 * context runs it restricted.
				 */
				if (superuser_arg(userid) ||
					(!(sec & SECURITY_RESTRICTED_OPERATION) && superuser_context()))
				{
					call.flinfo = flinfo;
					call.real = flinfo->fn_addr;
					/* the same FmgrInfo again, from within its own call */
					if (call.real == user_code_call)
					{
						int			i;

						for (i = ncalls - 1; i >= 0; i--)
							if (calls[i].real != NULL && calls[i].flinfo == flinfo)
							{
								call.real = calls[i].real;
								break;
							}
					}
					call.owner = owner;
					flinfo->fn_addr = user_code_call;
				}
			}
		}
		calls[ncalls++] = call;
		if (call.counted)
			extension_depth++;
		if (call.super)
			superuser_depth++;
		return;
	}

	if (ncalls > 0)
	{
		KsCall		call = calls[--ncalls];

		if (call.counted)
			extension_depth--;
		if (call.super)
			superuser_depth--;
		if (call.real != NULL)
			call.flinfo->fn_addr = call.real;
	}
	if (prev_fmgr_hook)
		prev_fmgr_hook(event, flinfo, arg);
}

void
kingres_shard_user_code_init(void)
{
	prev_needs_fmgr_hook = needs_fmgr_hook;
	prev_fmgr_hook = fmgr_hook;
	needs_fmgr_hook = user_code_needs_fmgr_hook;
	fmgr_hook = user_code_fmgr_hook;
}
