/*-------------------------------------------------------------------------
 *
 * owner_exec.c
 *	  Statements that copy rows into a table of a user run as the owner of
 *	  that table.
 *
 * The expressions of the table (indexes and their predicates, CHECK
 * constraints, generated columns, defaults, domain checks, triggers) are
 * evaluated while a row is written.  As in the index builds and the logical
 * replication workers of PostgreSQL, they are evaluated as the owner of the
 * table under SECURITY_RESTRICTED_OPERATION.
 *
 * The privileges of the statement itself are still those of the caller, who is
 * a superuser: the statement is made by this extension, the owner may have no
 * privilege on a table that is guarded, and row-level security must not hide
 * rows from a copy.  So the permission entries of the analyzed statement name
 * the caller (checkAsUser), and only then the session becomes the owner.  Only
 * the one armed statement is treated so: a statement that a function of the
 * table runs has the privileges of the owner.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/owner_exec.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "catalog/pg_type.h"
#include "executor/executor.h"
#include "executor/spi.h"
#include "fmgr.h"
#include "miscadmin.h"
#include "nodes/nodeFuncs.h"
#include "nodes/params.h"
#include "nodes/parsenodes.h"
#include "parser/analyze.h"
#include "parser/parse_param.h"
#include "utils/acl.h"
#include "utils/array.h"
#include "utils/builtins.h"
#include "utils/guc.h"
#include "utils/lsyscache.h"
#include "utils/syscache.h"
#include "access/htup_details.h"
#include "catalog/pg_class.h"

#include "owner_exec.h"
#include "pg_compat.h"

PG_FUNCTION_INFO_V1(kingres_internal_as_owner);
PG_FUNCTION_INFO_V1(kingres_internal_as_role);

static post_parse_analyze_hook_type prev_post_parse_analyze = NULL;
static bool armed = false;
static Oid	armed_owner = InvalidOid;
static Oid	armed_checker = InvalidOid;
static int	armed_sec = 0;
static const char *running_statement = NULL;
static ExecutorStart_hook_type prev_executor_start = NULL;

static bool
check_as_walker(Node *node, Oid *checker)
{
	if (node == NULL)
		return false;
	if (IsA(node, Query))
	{
		Query	   *query = (Query *) node;
		ListCell   *lc;

		foreach(lc, query->rteperminfos)
			lfirst_node(RTEPermissionInfo, lc)->checkAsUser = *checker;
		return query_tree_walker(query, check_as_walker, checker, 0);
	}
	return expression_tree_walker(node, check_as_walker, checker);
}

static void
owner_exec_post_parse_analyze(ParseState *pstate, Query *query, KS_JUMBLE_STATE *jstate)
{
	if (prev_post_parse_analyze)
		prev_post_parse_analyze(pstate, query, jstate);
	/*
	 * Only the armed statement itself: a function of a literal of its may parse
	 * statements of its own while this one is analyzed.
	 */
	if (!armed || pstate->parentParseState != NULL || pstate->p_sourcetext == NULL ||
		strcmp(pstate->p_sourcetext, running_statement) != 0)
		return;
	armed = false;
	(void) check_as_walker((Node *) query, &armed_checker);
	SetUserIdAndSecContext(armed_owner,
						   armed_sec | SECURITY_LOCAL_USERID_CHANGE | SECURITY_RESTRICTED_OPERATION);
}

/*
 * The armed statement must not run before the switch was made for it.  The
 * analysis of every statement this file runs passes the hook above, so this is
 * not reached.
 */
static void
owner_exec_executor_start(QueryDesc *queryDesc, int eflags)
{
	if (armed && queryDesc->sourceText != NULL &&
		strcmp(queryDesc->sourceText, running_statement) == 0)
		kingres_shard_owner_exec_check();
	if (prev_executor_start)
		prev_executor_start(queryDesc, eflags);
	else
		standard_ExecutorStart(queryDesc, eflags);
}

/* Raise unless the switch of the armed statement has been made. */
void
kingres_shard_owner_exec_check(void)
{
	if (armed)
		ereport(ERROR,
				(errcode(ERRCODE_INTERNAL_ERROR),
				 errmsg("a copy of rows was not switched to the owner of the table")));
}

void
kingres_shard_owner_exec_init(void)
{
	prev_post_parse_analyze = post_parse_analyze_hook;
	post_parse_analyze_hook = owner_exec_post_parse_analyze;
	prev_executor_start = ExecutorStart_hook;
	ExecutorStart_hook = owner_exec_executor_start;
}

const char *
kingres_shard_owner_exec_statement(void)
{
	return running_statement;
}

static void
owner_exec_arm(KsOwnerExec *st, Oid owner, const char *statement)
{
	st->armed = armed;
	st->owner = armed_owner;
	st->checker = armed_checker;
	st->sec = armed_sec;
	armed_owner = owner;

	GetUserIdAndSecContext(&st->save_userid, &st->save_sec);
	armed_checker = st->save_userid;
	armed_sec = st->save_sec;
	st->guc_nest = NewGUCNestLevel();
	/* a parallel worker does not know that the extension is at work: none while the owner's code may run */
	(void) set_config_option("max_parallel_workers_per_gather", "0", PGC_USERSET, PGC_S_SESSION, GUC_ACTION_SAVE, true, 0, false);
	(void) set_config_option("max_parallel_maintenance_workers", "0", PGC_USERSET, PGC_S_SESSION, GUC_ACTION_SAVE, true, 0, false);
	st->statement = running_statement;
	running_statement = statement;
	armed = true;
}

void
kingres_shard_owner_exec_begin(KsOwnerExec *st, Oid relid, const char *statement)
{
	HeapTuple	tup;
	Oid			owner;

	tup = SearchSysCache1(RELOID, ObjectIdGetDatum(relid));
	if (!HeapTupleIsValid(tup))
		ereport(ERROR,
				(errcode(ERRCODE_UNDEFINED_TABLE),
				 errmsg("relation with OID %u does not exist", relid)));
	owner = ((Form_pg_class) GETSTRUCT(tup))->relowner;
	ReleaseSysCache(tup);
	owner_exec_arm(st, owner, statement);
}

/* Also after an error: the abort restores the user and the settings, the flags are ours. */
void
kingres_shard_owner_exec_end(KsOwnerExec *st)
{
	armed = st->armed;
	armed_owner = st->owner;
	armed_checker = st->checker;
	armed_sec = st->sec;
	running_statement = st->statement;
	AtEOXact_GUC(false, st->guc_nest);
	SetUserIdAndSecContext(st->save_userid, st->save_sec);
}

/*
 * Planning a read of a table evaluates the constant parts of the expressions of
 * its indexes and constraints: for a table of a role that is not a superuser the
 * cursor is analyzed and planned as that role.  The rows are fetched by the
 * caller, with its own rights.
 */
Portal
kingres_shard_owner_cursor_open(Oid relid, const char *query, int nargs, Oid *types, Datum *values)
{
	KsOwnerExec st;
	SPIPlanPtr	plan;
	Portal		portal = NULL;
	HeapTuple	tup;
	bool		as_owner;

	tup = SearchSysCache1(RELOID, ObjectIdGetDatum(relid));
	if (!HeapTupleIsValid(tup))
		elog(ERROR, "cache lookup failed for relation %u", relid);
	/* not for a partitioned table: its read may go to other nodes, with the rights of the session */
	as_owner = ((Form_pg_class) GETSTRUCT(tup))->relkind == RELKIND_RELATION &&
		!superuser_arg(((Form_pg_class) GETSTRUCT(tup))->relowner);
	ReleaseSysCache(tup);

	if (as_owner)
		kingres_shard_owner_exec_begin(&st, relid, query);
	PG_TRY();
	{
		plan = SPI_prepare(query, nargs, types);
		if (plan == NULL)
			elog(ERROR, "could not prepare a read: %s", SPI_result_code_string(SPI_result));
		if (as_owner)
			kingres_shard_owner_exec_check();
		portal = SPI_cursor_open(NULL, plan, values, NULL, true);
	}
	PG_FINALLY();
	{
		if (as_owner)
			kingres_shard_owner_exec_end(&st);
	}
	PG_END_TRY();
	if (portal == NULL)
		elog(ERROR, "could not open a cursor");
	return portal;
}

/*
 * The statement with one parameter per element of params: the types are read
 * from the statement, as for a statement of a client, and each value goes
 * through the input function of its type after the switch to the owner.
 */
typedef struct KsVarParams
{
	Oid		   *types;
	int			ntypes;
} KsVarParams;

static void
var_params_setup(ParseState *pstate, void *arg)
{
	KsVarParams *vp = (KsVarParams *) arg;

	setup_parse_variable_parameters(pstate, &vp->types, &vp->ntypes);
}

static int
run_scalar_params(const char *stmt, ArrayType *arr)
{
	KsVarParams vp = {0};
	SPIPrepareOptions prepare = {0};
	SPIExecuteOptions execute = {0};
	SPIPlanPtr	plan;
	ParamListInfo params;
	Datum	   *elems;
	bool	   *nulls;
	int			nelems;
	int			i;

	deconstruct_array_builtin(arr, TEXTOID, &elems, &nulls, &nelems);
	/* the parser grows the array where it is: made here, it outlives the analysis */
	vp.types = palloc0(sizeof(Oid) * Max(nelems, 1));
	prepare.parserSetup = var_params_setup;
	prepare.parserSetupArg = &vp;
	plan = SPI_prepare_extended(stmt, &prepare);
	if (plan == NULL)
		elog(ERROR, "could not prepare a statement: %s", SPI_result_code_string(SPI_result));
	kingres_shard_owner_exec_check();
	if (vp.ntypes != nelems)
		elog(ERROR, "a statement has %d parameters and %d values", vp.ntypes, nelems);
	params = makeParamList(nelems);
	for (i = 0; i < nelems; i++)
	{
		ParamExternData *p = &params->params[i];
		Oid			infunc;
		Oid			ioparam;

		getTypeInputInfo(vp.types[i], &infunc, &ioparam);
		p->value = OidInputFunctionCall(infunc,
										nulls[i] ? NULL : TextDatumGetCString(elems[i]),
										ioparam, -1);
		p->isnull = nulls[i];
		p->pflags = PARAM_FLAG_CONST;
		p->ptype = vp.types[i];
	}
	execute.params = params;
	execute.read_only = false;
	return SPI_execute_plan_extended(plan, &execute);
}

/*
 * kingres.internal_as_owner(rel regclass, stmt text, params text[]) returns text
 *
 * Run stmt as the owner of rel.  params is NULL, a one-dimensional array of the
 * values of the parameters $1, $2, ... of the statement, or a two-dimensional array
 * whose rows are the parameters $1, $2, ... of the statement, each a text[].
 * The answer is the first column of the only row, or the number of rows.
 * Superusers only.
 */
Datum
kingres_internal_as_owner(PG_FUNCTION_ARGS)
{
	Oid			relid;
	char	   *stmt;
	int			nargs = 0;
	Oid		   *types = NULL;
	Datum	   *values = NULL;
	char	   *answer = NULL;
	uint64		processed = 0;
	MemoryContext callercxt = CurrentMemoryContext;
	ArrayType  *scalars = NULL;
	KsOwnerExec st;

	if (!superuser())
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied: this function is for superusers")));
	if (PG_ARGISNULL(0) || PG_ARGISNULL(1))
		PG_RETURN_NULL();
	relid = PG_GETARG_OID(0);
	stmt = text_to_cstring(PG_GETARG_TEXT_PP(1));

	if (!PG_ARGISNULL(2))
	{
		ArrayType  *arr = PG_GETARG_ARRAYTYPE_P(2);
		Datum	   *elems;
		bool	   *nulls;
		int			nelems;
		int			width;
		int			i;

		if (ARR_NDIM(arr) == 1)
			scalars = arr;
		else if (ARR_NDIM(arr) != 2)
			ereport(ERROR,
					(errcode(ERRCODE_ARRAY_SUBSCRIPT_ERROR),
					 errmsg("the parameters must be an array of one or two dimensions")));
		if (scalars == NULL)
		{
			deconstruct_array_builtin(arr, TEXTOID, &elems, &nulls, &nelems);
			nargs = ARR_DIMS(arr)[0];
			width = ARR_DIMS(arr)[1];
			types = palloc(sizeof(Oid) * nargs);
			values = palloc(sizeof(Datum) * nargs);
			for (i = 0; i < nargs; i++)
			{
				int			dims[1];
				int			lbs[1];

				dims[0] = width;
				lbs[0] = 1;
				types[i] = TEXTARRAYOID;
				values[i] = PointerGetDatum(construct_md_array(&elems[i * width], &nulls[i * width],
															   1, dims, lbs, TEXTOID, -1, false,
															   TYPALIGN_INT));
			}
		}
	}

	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	kingres_shard_owner_exec_begin(&st, relid, stmt);
	PG_TRY();
	{
		int			ret;

		if (scalars != NULL)
			ret = run_scalar_params(stmt, scalars);
		else
			ret = SPI_execute_with_args(stmt, nargs, types, values, NULL, false, 0);
		if (ret < 0)
			elog(ERROR, "could not run a statement as the owner of a table: %s",
				 SPI_result_code_string(ret));
		kingres_shard_owner_exec_check();
		processed = SPI_processed;
		if (SPI_tuptable != NULL && SPI_processed == 1)
		{
			char	   *v = SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, 1);

			if (v != NULL)
				answer = MemoryContextStrdup(callercxt, v);
		}
	}
	PG_FINALLY();
	{
		kingres_shard_owner_exec_end(&st);
	}
	PG_END_TRY();
	SPI_finish();

	if (answer == NULL)
		answer = psprintf(UINT64_FORMAT, processed);
	PG_RETURN_TEXT_P(cstring_to_text(answer));
}

/*
 * kingres.internal_as_role(role name, stmt text) returns text
 *
 * Run stmt as the role, as kingres.internal_as_owner() does, for a statement
 * that makes the first object of that role in a place.  Superusers only.
 */
Datum
kingres_internal_as_role(PG_FUNCTION_ARGS)
{
	char	   *role = NameStr(*PG_GETARG_NAME(0));
	char	   *stmt = text_to_cstring(PG_GETARG_TEXT_PP(1));
	Oid			owner;
	uint64		processed = 0;
	KsOwnerExec st;

	if (!superuser())
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied: this function is for superusers")));
	owner = get_role_oid(role, false);
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	owner_exec_arm(&st, owner, stmt);
	PG_TRY();
	{
		int			ret = SPI_execute(stmt, false, 0);

		if (ret < 0)
			elog(ERROR, "could not run a statement as a role: %s", SPI_result_code_string(ret));
		kingres_shard_owner_exec_check();
		processed = SPI_processed;
	}
	PG_FINALLY();
	{
		kingres_shard_owner_exec_end(&st);
	}
	PG_END_TRY();
	SPI_finish();
	PG_RETURN_TEXT_P(cstring_to_text(psprintf(UINT64_FORMAT, processed)));
}
