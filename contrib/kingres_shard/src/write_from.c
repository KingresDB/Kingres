/*-------------------------------------------------------------------------
 *
 * write_from.c
 *	  UPDATE ... FROM and DELETE ... USING of a distributed table that read other tables.
 *
 * The target is a hash-distributed table.  The relations of FROM / USING are of two kinds:
 *
 *	stay   a reference table, or a distributed table of the target's colocation group that the
 *		   statement joins to the target (directly or through other such tables) on the
 *		   distribution keys: a target row and every row of it that can match are on one group.
 *
 *	move   everything else: a distributed table of another colocation group or joined on other
 *		   columns, a local table, a sub-select, a join, a VALUES list, a function.  The origin
 *		   reads these as one SELECT of its own (with the conditions of WHERE that name only
 *		   them), and a sub-select over unnest() of array parameters stands for them in the text
 *		   that the groups run (design 3.1 of the phase 12 design, as for the source of a MERGE).
 *
 * With nothing to move (rp = 0) the whole statement runs on every group over its own buckets.
 * With a read side to move (rp = 1) the rows go to the group of the bucket of the expression
 * that WHERE equates with the distribution column of the target (routed), or to every group
 * when there is no such condition.  The groups apply their own part of the statement in one
 * distributed transaction (two-phase commit when several write).
 *
 * What a group accepts is decided by kingres_shard_write_fragment_analyze() on the parse of the
 * text it received, with the same function the origin used on the text it made; whatever that
 * function does not recognise is refused, so a forged fragment is never run.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/write_from.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/htup_details.h"
#include "access/table.h"
#include "catalog/pg_class.h"
#include "catalog/pg_collation_d.h"
#include "catalog/pg_type_d.h"
#include "lib/stringinfo.h"
#include "miscadmin.h"
#include "nodes/makefuncs.h"
#include "nodes/nodeFuncs.h"
#include "optimizer/optimizer.h"
#include "parser/analyze.h"
#include "parser/parse_node.h"
#include "parser/parse_relation.h"
#include "parser/parsetree.h"
#include "rewrite/rewriteManip.h"
#include "tcop/tcopprot.h"
#include "utils/acl.h"
#include "utils/builtins.h"
#include "utils/guc.h"
#include "utils/lsyscache.h"
#include "utils/memutils.h"
#include "utils/ruleutils.h"
#include "utils/rel.h"
#include "utils/syscache.h"
#include "utils/typcache.h"

#include "catalog.h"
#include "kingres_shard.h"
#include "node_conn.h"
#include "pushdown.h"
#include "repartition.h"
#include "shippable.h"
#include "write_from.h"

bool		kingres_shard_enable_write_from = true;
int			kingres_shard_write_from_max_source_kb = 65536;

void
kingres_shard_write_from_init(void)
{
	DefineCustomBoolVariable("kingres_shard.enable_write_from",
							 "Run an UPDATE ... FROM or DELETE ... USING of a distributed table that reads other tables on the shard groups.",
							 "When off, such a statement is refused as in 0.9.",
							 &kingres_shard_enable_write_from,
							 true,
							 PGC_USERSET, 0,
							 NULL, NULL, NULL);
	DefineCustomIntVariable("kingres_shard.write_from_max_source_bytes",
							"The most that this node holds of the rows that an UPDATE ... FROM or DELETE ... USING reads and sends to the shard groups.",
							"A statement whose read side needs more fails before any group has run anything; restrict the read side, or raise the setting.",
							&kingres_shard_write_from_max_source_kb,
							65536, 1024, 524288,
							PGC_USERSET, GUC_UNIT_KB,
							NULL, NULL, NULL);
}

#define WF_NO(msg) do { *why = (msg); return false; } while (0)

/* ======================================================================
 * Small helpers
 * ====================================================================== */

static Node *
wf_strip_relabel(Node *n)
{
	while (n != NULL && IsA(n, RelabelType))
		n = (Node *) ((RelabelType *) n)->arg;
	return n;
}

static void
wf_flatten_and(Node *qual, List **out)
{
	if (qual == NULL)
		return;
	if (IsA(qual, BoolExpr) && ((BoolExpr *) qual)->boolop == AND_EXPR)
	{
		ListCell   *lc;

		foreach(lc, ((BoolExpr *) qual)->args)
			wf_flatten_and((Node *) lfirst(lc), out);
		return;
	}
	*out = lappend(*out, qual);
}

static bool
wf_relation_has_rls(Oid relid)
{
	HeapTuple	tup = SearchSysCache1(RELOID, ObjectIdGetDatum(relid));
	bool		rls;

	if (!HeapTupleIsValid(tup))
		return true;
	rls = ((Form_pg_class) GETSTRUCT(tup))->relrowsecurity;
	ReleaseSysCache(tup);
	return rls;
}

/* The entry of a table of the catalog, copied: a call that reads the catalog can make this backend load it again. */
static const KsDistTable *
wf_lookup_stable(Oid relid)
{
	const KsDistTable *dt = kingres_shard_lookup_dist_table(relid);
	KsDistTable *copy;

	if (dt == NULL)
		return NULL;
	copy = palloc(sizeof(KsDistTable));
	memcpy(copy, dt, sizeof(KsDistTable));
	if (dt->coloc != NULL)
		copy->coloc = kingres_shard_coloc_copy(dt->coloc);
	return copy;
}

static bool
wf_int_family(Oid t)
{
	return t == INT2OID || t == INT4OID || t == INT8OID;
}

typedef struct WfParams
{
	int			maxid;
	Oid		   *types;
	int			n;
} WfParams;

static bool
wf_param_walker(Node *node, WfParams *pt)
{
	if (node == NULL)
		return false;
	if (IsA(node, Param))
	{
		Param	   *p = (Param *) node;

		if (p->paramkind == PARAM_EXTERN && p->paramid > 0)
		{
			if (p->paramid > pt->maxid)
				pt->maxid = p->paramid;
			if (p->paramid > pt->n)
			{
				int			i;

				pt->types = pt->types ? repalloc(pt->types, sizeof(Oid) * p->paramid) : palloc(sizeof(Oid) * p->paramid);
				for (i = pt->n; i < p->paramid; i++)
					pt->types[i] = InvalidOid;
				pt->n = p->paramid;
			}
			pt->types[p->paramid - 1] = p->paramtype;
		}
		return false;
	}
	if (IsA(node, Query))
		return query_tree_walker((Query *) node, wf_param_walker, pt, 0);
	return expression_tree_walker(node, wf_param_walker, pt);
}

/* Parse and rewrite the text of a statement under the transmission modes, the way a receiving group does. */
static Query *
wf_parse_text(const char *text, Oid *ptypes, int nparams, const char **why)
{
	List	   *raw;
	List	   *rewritten;
	Query	   *rq;
	int			nest = kingres_shard_set_transmission_modes();

	raw = pg_parse_query(text);
	if (list_length(raw) != 1)
	{
		kingres_shard_reset_transmission_modes(nest);
		*why = "the deparsed text is not one statement";
		return NULL;
	}
	rq = parse_analyze_fixedparams(linitial_node(RawStmt, raw), text, ptypes, nparams, NULL);
	rewritten = pg_rewrite_query(rq);
	kingres_shard_reset_transmission_modes(nest);
	if (list_length(rewritten) != 1)
	{
		*why = "the deparsed text is rewritten into several statements";
		return NULL;
	}
	return linitial_node(Query, rewritten);
}

/* What the text of a write cannot carry about its target: policies, check options, another role's rights, a view. */
static bool
wf_guards(Query *q, RangeTblEntry *trte, const char **why)
{
	RTEPermissionInfo *tperm;
	ListCell   *lc;

	if (q->cteList != NIL || q->hasRecursive || q->hasModifyingCTE)
		WF_NO("it has a WITH clause");
	if (q->hasSubLinks)
		WF_NO("it has a sub-select in an expression");
	if (q->rowMarks != NIL)
		WF_NO("it locks rows");
	if (q->withCheckOptions != NIL)
		WF_NO("the rows are checked against a view or a row-level security policy");
	if (trte->rtekind != RTE_RELATION || trte->relkind != RELKIND_PARTITIONED_TABLE)
		WF_NO("its target is not a partitioned (distributed) table");
	if (trte->securityQuals != NIL || wf_relation_has_rls(trte->relid))
		WF_NO("the target has row-level security");
	tperm = getRTEPermissionInfo(q->rteperminfos, trte);
	if (OidIsValid(tperm->checkAsUser) && tperm->checkAsUser != GetUserId())
		WF_NO("the target is written with the rights of another role (a view of another owner)");
	foreach(lc, q->rtable)
	{
		RangeTblEntry *rte = (RangeTblEntry *) lfirst(lc);

		if (rte->rtekind == RTE_RELATION && rte->relkind == RELKIND_VIEW)
			WF_NO(psprintf("the statement was written through view \"%s\"", get_rel_name(rte->relid)));
	}
	if (q->commandType == CMD_UPDATE)
	{
		const KsDistTable *tdt = wf_lookup_stable(trte->relid);

		foreach(lc, q->targetList)
		{
			TargetEntry *te = lfirst_node(TargetEntry, lc);

			if (tdt != NULL && !te->resjunk && te->resno == tdt->dist_attno)
				WF_NO("it assigns the distribution column (the row would have to move to another bucket)");
		}
	}
	return true;
}

/* Is the clause "a = b" of the hash operator family of the colocation group, under its collation, between two bare columns?  The columns, or false. */
static bool
wf_key_equality(Node *clause, Oid hash_opf, Oid collation, Var **va, Var **vb)
{
	OpExpr	   *op;
	Node	   *l;
	Node	   *r;

	if (clause == NULL || !IsA(clause, OpExpr))
		return false;
	op = (OpExpr *) clause;
	if (list_length(op->args) != 2 || !OidIsValid(hash_opf) || !op_in_opfamily(op->opno, hash_opf))
		return false;
	if (op->inputcollid != collation || (OidIsValid(op->inputcollid) && !get_collation_isdeterministic(op->inputcollid)))
		return false;
	l = wf_strip_relabel((Node *) linitial(op->args));
	r = wf_strip_relabel((Node *) lsecond(op->args));
	if (l == NULL || r == NULL || !IsA(l, Var) || !IsA(r, Var))
		return false;
	*va = (Var *) l;
	*vb = (Var *) r;
	return ((Var *) l)->varlevelsup == 0 && ((Var *) r)->varlevelsup == 0;
}

/*
 * The conjunct of WHERE that equates the distribution column of the target with an expression of the moved relations only
 * (the columns of `moved`, no volatile function), whose value can be placed in the bucket map of the group.  *route is the
 * expression.  moved = NULL: the columns of the shipped sub-select (rti `only`).
 */
static bool
wf_is_key_var(Node *n, const Index *krti, const AttrNumber *katt, int nk)
{
	int			i;

	if (n == NULL || !IsA(n, Var) || ((Var *) n)->varlevelsup != 0)
		return false;
	for (i = 0; i < nk; i++)
		if (((Var *) n)->varno == krti[i] && ((Var *) n)->varattno == katt[i])
			return true;
	return false;
}

static bool
wf_find_route(List *conj, const Index *krti, const AttrNumber *katt, int nk, const KsDistTable *tdt, Bitmapset *moved, Node **route)
{
	ListCell   *lc;
	TypeCacheEntry *tce = lookup_type_cache(tdt->coloc->dist_type, TYPECACHE_HASH_OPFAMILY);

	if (!OidIsValid(tce->hash_opf))
		return false;
	foreach(lc, conj)
	{
		OpExpr	   *op;
		Node	   *l;
		Node	   *r;
		Node	   *e;
		List	   *vars;
		ListCell   *lc2;
		bool		only = true;
		Oid			et;

		if (!IsA(lfirst(lc), OpExpr))
			continue;
		op = (OpExpr *) lfirst(lc);
		if (list_length(op->args) != 2 || !op_in_opfamily(op->opno, tce->hash_opf))
			continue;
		if (op->inputcollid != tdt->coloc->collation ||
			(OidIsValid(op->inputcollid) && !get_collation_isdeterministic(op->inputcollid)))
			continue;
		l = wf_strip_relabel((Node *) linitial(op->args));
		r = wf_strip_relabel((Node *) lsecond(op->args));
		if (wf_is_key_var(l, krti, katt, nk))
			e = (Node *) lsecond(op->args);
		else if (wf_is_key_var(r, krti, katt, nk))
			e = (Node *) linitial(op->args);
		else
			continue;
		if (contain_volatile_functions(e))
			continue;
		vars = pull_var_clause(e, 0);
		foreach(lc2, vars)
		{
			Var		   *v = (Var *) lfirst(lc2);

			if (v->varlevelsup != 0 || v->varattno <= 0 || !bms_is_member((int) v->varno, moved))
				only = false;
		}
		if (!only)
			continue;
		/* the value is hashed as the column is: the same type, or both of the integer family */
		et = exprType(e);
		if (!(et == tdt->coloc->dist_type || (wf_int_family(et) && wf_int_family(tdt->coloc->dist_type))))
			continue;
		*route = e;
		return true;
	}
	return false;
}

/* ======================================================================
 * The marker
 * ====================================================================== */

char *
kingres_shard_write_marker(int64 place, int rp, int rt)
{
	return psprintf(KS_WRITE_JOIN_MARKER_PREFIX "place=" INT64_FORMAT " rp=%d rt=%d */ ", place, rp, rt);
}

bool
kingres_shard_parse_write_marker(const char *query_string, int64 *place, int *rp, int *rt)
{
	const char *p;
	char	   *end;

	if (query_string == NULL ||
		strncmp(query_string, KS_WRITE_JOIN_MARKER_PREFIX, strlen(KS_WRITE_JOIN_MARKER_PREFIX)) != 0)
		return false;
	p = query_string + strlen(KS_WRITE_JOIN_MARKER_PREFIX);
	if (strncmp(p, "place=", 6) != 0)
		return false;
	p += 6;
	*place = strtoll(p, &end, 10);
	if (end == p || strncmp(end, " rp=", 4) != 0)
		return false;
	p = end + 4;
	*rp = (int) strtol(p, &end, 10);
	if (end == p || *rp < 0 || *rp > 1 || strncmp(end, " rt=", 4) != 0)
		return false;
	p = end + 4;
	*rt = (int) strtol(p, &end, 10);
	if (end == p || *rt < 0 || *rt > 1)
		return false;
	return strncmp(end, " */ ", 4) == 0;
}

/* ======================================================================
 * The decision of a group
 * ====================================================================== */

/*
 * The condition of WHERE that the text of a routed write must have: the distribution key of the target, or of a table that the
 * analysis has put in its key class (they are equal in every row of the join), equated with an expression of the shipped sub-select.
 */
static bool
wf_text_has_route(Query *q, const KsDistTable *tdt, const KsPushdown *pd, Index shipped_rti)
{
	List	   *conj = NIL;
	Node	   *route = NULL;
	Index	   *krti = palloc(sizeof(Index) * (list_length(pd->rels) + 1));
	AttrNumber *katt = palloc(sizeof(AttrNumber) * (list_length(pd->rels) + 1));
	int			nk = 0;
	ListCell   *lc;

	foreach(lc, pd->rels)
	{
		KsPdRel    *r = (KsPdRel *) lfirst(lc);

		if (r->reference)
			continue;
		krti[nk] = r->rti;
		katt[nk] = r->dist_attno;
		nk++;
	}
	wf_flatten_and(q->jointree != NULL ? q->jointree->quals : NULL, &conj);
	return wf_find_route(conj, krti, katt, nk, tdt, bms_make_singleton((int) shipped_rti), &route);
}

bool
kingres_shard_write_fragment_analyze(Query *q, int rp, int rt, KsWriteFrom *w, const char **why)
{
	const KsDistTable *tdt;
	RangeTblEntry *trte;
	ListCell   *lc;
	Index		rti = 0;
	Index		shipped_rti = 0;
	int			nshipped = 0;
	Query	   *s;
	KsPushdown	pd;
	const char *reason = NULL;

	memset(w, 0, sizeof(*w));
	if ((q->commandType != CMD_UPDATE && q->commandType != CMD_DELETE) || q->resultRelation <= 0)
		WF_NO("it is not an UPDATE or DELETE");
	trte = rt_fetch(q->resultRelation, q->rtable);
	if (trte->rtekind != RTE_RELATION)
		WF_NO("its target is not a table");
	tdt = wf_lookup_stable(trte->relid);
	if (tdt == NULL || tdt->is_reference)
		WF_NO("its target is not a distributed table");
	if (!wf_guards(q, trte, why))
		return false;

	foreach(lc, q->rtable)
	{
		RangeTblEntry *rte = (RangeTblEntry *) lfirst(lc);

		rti++;
		if (rti == (Index) q->resultRelation)
			continue;
		switch (rte->rtekind)
		{
			case RTE_RELATION:
			case RTE_JOIN:
			case RTE_RESULT:
				break;
			case RTE_SUBQUERY:
				if (rte->lateral || rte->inh || !kingres_shard_repart_shipped_shape(rte->subquery, NULL))
					WF_NO("the text reads a sub-select that is not the one that stands for a shipped read side");
				nshipped++;
				shipped_rti = rti;
				break;
			default:
				WF_NO("the text reads something other than tables (a function, a VALUES list or a CTE)");
		}
	}
	if (nshipped != rp)
		WF_NO("the shipped sub-selects of the text are not the ones the marker counts");

	/* the tables are joined so that each group can answer for its own rows: the analysis of a unit of pushdown */
	s = copyObject(q);
	s->commandType = CMD_SELECT;
	s->resultRelation = 0;
	s->returningList = NIL;
	s->targetList = NIL;
	if (!kingres_shard_pushdown_analyze(s, &pd, &reason))
		WF_NO(psprintf("the tables are not colocated and joined on their distribution keys: %s", reason));
	if (pd.colocation_id != tdt->colocation_id)
		WF_NO("it reads distributed tables of another colocation group than the target");
	if (rt == 1 && (rp != 1 || !wf_text_has_route(q, tdt, &pd, shipped_rti)))
		WF_NO("the text does not equate the distribution column of the target with an expression of the shipped rows, which the rows were routed by");
	if (!kingres_shard_stmt_shippable_write(q, trte->relid, tdt->colocation_id, &reason))
		WF_NO(reason ? reason : "it cannot be shipped");

	w->target_relid = trte->relid;
	w->target_rti = (Index) q->resultRelation;
	w->colocation_id = tdt->colocation_id;
	w->dist_attno = tdt->dist_attno;
	w->rp = rp;
	w->routed = (rt == 1);
	foreach(lc, q->rtable)
	{
		RangeTblEntry *rte = (RangeTblEntry *) lfirst(lc);

		if (rte->rtekind == RTE_RELATION)
			w->relids = list_append_unique_oid(w->relids, rte->relid);
	}
	return true;
}

/* ======================================================================
 * The decision of the origin
 * ====================================================================== */

typedef struct WfCol
{
	Index		varno;			/* 0: the counter column of a read side that the text uses no column of */
	AttrNumber	attno;
	Oid			type;
	int32		typmod;
	Oid			coll;
	Index		synno;			/* the name the statement gave the column (a join alias): the SELECT of the read side prints it */
	AttrNumber	synatt;
} WfCol;

typedef struct WfRemap
{
	List	   *cols;			/* of WfCol * */
	Index		newrti;
} WfRemap;

static int
wf_col_index(List *cols, Index varno, AttrNumber attno)
{
	ListCell   *lc;
	int			i = 0;

	foreach(lc, cols)
	{
		WfCol	   *c = (WfCol *) lfirst(lc);

		if (c->varno == varno && c->attno == attno)
			return i;
		i++;
	}
	return -1;
}

static Node *
wf_remap_mutator(Node *node, WfRemap *r)
{
	if (node == NULL)
		return NULL;
	if (IsA(node, Var))
	{
		Var		   *v = (Var *) node;

		if (v->varlevelsup == 0)
		{
			int			i = wf_col_index(r->cols, v->varno, v->varattno);

			if (i >= 0)
			{
				Var		   *nv = copyObject(v);

				nv->varno = r->newrti;
				nv->varattno = (AttrNumber) (i + 1);
				nv->varnosyn = r->newrti;
				nv->varattnosyn = (AttrNumber) (i + 1);
				return (Node *) nv;
			}
		}
		return node;
	}
	return expression_tree_mutator(node, wf_remap_mutator, r);
}

static void
wf_item_rtis(Node *n, Bitmapset **s)
{
	if (n == NULL)
		return;
	if (IsA(n, RangeTblRef))
		*s = bms_add_member(*s, ((RangeTblRef *) n)->rtindex);
	else if (IsA(n, JoinExpr))
	{
		JoinExpr   *j = (JoinExpr *) n;

		if (j->rtindex > 0)
			*s = bms_add_member(*s, j->rtindex);
		wf_item_rtis(j->larg, s);
		wf_item_rtis(j->rarg, s);
	}
	else if (IsA(n, FromExpr))
	{
		ListCell   *lc;

		foreach(lc, ((FromExpr *) n)->fromlist)
			wf_item_rtis((Node *) lfirst(lc), s);
	}
}

/* The columns of the read side that the text of the groups uses, and the Vars that make them. */
static void
wf_add_cols(List **cols, Node *expr, Bitmapset *moved)
{
	List	   *vars = pull_var_clause(expr, 0);
	ListCell   *lc;

	foreach(lc, vars)
	{
		Var		   *v = (Var *) lfirst(lc);
		WfCol	   *c;

		if (v->varlevelsup != 0 || !bms_is_member((int) v->varno, moved))
			continue;
		if (wf_col_index(*cols, v->varno, v->varattno) >= 0)
			continue;
		c = palloc0(sizeof(WfCol));
		c->varno = v->varno;
		c->attno = v->varattno;
		c->type = v->vartype;
		c->typmod = v->vartypmod;
		c->coll = v->varcollid;
		c->synno = v->varnosyn;
		c->synatt = v->varattnosyn;
		*cols = lappend(*cols, c);
	}
}

bool
kingres_shard_write_from_build(Query *q, KsWriteFrom *w, const char **why)
{
	RangeTblEntry *trte;
	const KsDistTable *tdt;
	TypeCacheEntry *tce;
	ListCell   *lc;
	List	   *conj = NIL;
	List	   *items = NIL;		/* the fromlist entries other than the target */
	List	   *move = NIL;
	Bitmapset  *chained = NULL;
	Bitmapset  *moved = NULL;
	AttrNumber *distatt;
	int			nrtes;
	bool		changed = true;
	WfParams	pt = {0, NULL, 0};
	Oid		   *ptypes;
	int			i;
	int			nest;

	memset(w, 0, sizeof(*w));
	if ((q->commandType != CMD_UPDATE && q->commandType != CMD_DELETE) || q->resultRelation <= 0)
		WF_NO("it is not an UPDATE or DELETE");
	trte = rt_fetch(q->resultRelation, q->rtable);
	if (trte->rtekind != RTE_RELATION)
		WF_NO("its target is not a table");
	tdt = wf_lookup_stable(trte->relid);
	if (tdt == NULL || tdt->is_reference)
		WF_NO("its target is not a distributed table");
	if (!kingres_shard_enable_write_from)
		WF_NO("it is switched off by kingres_shard.enable_write_from");
	if (!wf_guards(q, trte, why))
		return false;
	if (q->jointree == NULL)
		WF_NO("it has no join tree");

	nrtes = list_length(q->rtable) + 1;
	distatt = palloc0(sizeof(AttrNumber) * nrtes);
	tce = lookup_type_cache(tdt->coloc->dist_type, TYPECACHE_HASH_OPFAMILY);
	wf_flatten_and(q->jointree->quals, &conj);

	foreach(lc, q->jointree->fromlist)
	{
		Node	   *n = (Node *) lfirst(lc);

		if (IsA(n, RangeTblRef) && ((RangeTblRef *) n)->rtindex == q->resultRelation)
			continue;
		items = lappend(items, n);
	}
	distatt[q->resultRelation] = tdt->dist_attno;
	chained = bms_add_member(chained, q->resultRelation);

	/* the tables of the colocation group that are joined to the target on the distribution keys stay (to a fixpoint) */
	while (changed)
	{
		changed = false;
		foreach(lc, items)
		{
			Node	   *n = (Node *) lfirst(lc);
			RangeTblEntry *rte;
			const KsDistTable *dt;
			ListCell   *lc2;
			Index		rti;

			if (!IsA(n, RangeTblRef))
				continue;
			rti = (Index) ((RangeTblRef *) n)->rtindex;
			if (bms_is_member((int) rti, chained))
				continue;
			rte = rt_fetch(rti, q->rtable);
			if (rte->rtekind != RTE_RELATION)
				continue;
			dt = kingres_shard_lookup_dist_table(rte->relid);
			if (dt == NULL || dt->is_reference || dt->colocation_id != tdt->colocation_id)
				continue;
			distatt[rti] = dt->dist_attno;
			foreach(lc2, conj)
			{
				Var		   *va;
				Var		   *vb;

				if (!wf_key_equality((Node *) lfirst(lc2), tce->hash_opf, tdt->coloc->collation, &va, &vb))
					continue;
				if ((va->varno == rti && va->varattno == dt->dist_attno && vb->varno < (Index) nrtes &&
					 bms_is_member((int) vb->varno, chained) && distatt[vb->varno] == vb->varattno) ||
					(vb->varno == rti && vb->varattno == dt->dist_attno && va->varno < (Index) nrtes &&
					 bms_is_member((int) va->varno, chained) && distatt[va->varno] == va->varattno))
				{
					chained = bms_add_member(chained, (int) rti);
					changed = true;
					break;
				}
			}
		}
	}
	foreach(lc, items)
	{
		Node	   *n = (Node *) lfirst(lc);
		bool		st = false;

		if (IsA(n, RangeTblRef))
		{
			Index		rti = (Index) ((RangeTblRef *) n)->rtindex;
			RangeTblEntry *rte = rt_fetch(rti, q->rtable);

			if (rte->rtekind == RTE_RELATION)
			{
				const KsDistTable *dt = kingres_shard_lookup_dist_table(rte->relid);

				if (dt != NULL && dt->is_reference)
					st = true;
				else if (bms_is_member((int) rti, chained))
					st = true;
			}
		}
		if (!st)
		{
			move = lappend(move, n);
			wf_item_rtis(n, &moved);
		}
	}

	/* the parameters of the statement: the arrays of the read side are numbered after them */
	(void) wf_param_walker((Node *) q, &pt);
	w->target_relid = trte->relid;
	w->target_rti = (Index) q->resultRelation;
	w->colocation_id = tdt->colocation_id;
	w->dist_attno = tdt->dist_attno;
	foreach(lc, q->rtable)
	{
		RangeTblEntry *rte = (RangeTblEntry *) lfirst(lc);

		if (rte->rtekind == RTE_RELATION)
			w->relids = list_append_unique_oid(w->relids, rte->relid);
	}
	ptypes = NULL;

	if (move == NIL)
	{
		/* everything stays: the whole statement runs on every group */
		char	   *body;
		Query	   *rq;
		KsWriteFrom w2;

		nest = kingres_shard_set_transmission_modes();
		body = pg_get_querydef(q, false);
		kingres_shard_reset_transmission_modes(nest);
		ptypes = palloc(sizeof(Oid) * Max(pt.n, 1));
		for (i = 0; i < pt.n; i++)
			ptypes[i] = OidIsValid(pt.types[i]) ? pt.types[i] : TEXTOID;
		rq = wf_parse_text(body, ptypes, pt.n, why);
		if (rq == NULL)
			return false;
		if (!kingres_shard_write_fragment_analyze(rq, 0, 0, &w2, why))
			return false;
		w->rp = 0;
		w->routed = false;
		w->text = body;
		return true;
	}

	/* ---- a read side to move ---- */
	{
		List	   *rest = NIL;
		List	   *movedonly = NIL;
		List	   *cols = NIL;
		Node	   *route = NULL;
		WfRemap		rm;
		Query	   *sq;
		Query	   *tq;
		Query	   *sub;
		Query	   *reparsed;
		RangeTblEntry *srte;
		List	   *colnames = NIL;
		List	   *tlist = NIL;
		List	   *fromlist = NIL;
		int			k;
		int			resno = 0;
		StringInfoData sel;
		StringInfoData from;
		StringInfoData sql;
		KsWriteFrom w2;
		RangeTblRef *srtr;
		Oid		   *ptypes2;

		foreach(lc, move)
		{
			Node	   *n = (Node *) lfirst(lc);

			if (IsA(n, RangeTblRef))
			{
				RangeTblEntry *rte = rt_fetch(((RangeTblRef *) n)->rtindex, q->rtable);

				if (rte->lateral)
					WF_NO("it reads a LATERAL item");
			}
			else if (IsA(n, JoinExpr))
			{
				/* a LATERAL item inside the join reads columns of the other items: the join is shipped whole, so only the target would be out of reach */
			}
		}
		/* the conditions of WHERE: those that name only the read side go to the read; the others stay in the text */
		foreach(lc, conj)
		{
			Node	   *c = (Node *) lfirst(lc);
			List	   *vars = pull_var_clause(c, 0);
			ListCell   *lv;
			int			nm = 0;
			int			no = 0;

			foreach(lv, vars)
			{
				Var		   *v = (Var *) lfirst(lv);

				if (v->varlevelsup != 0)
					WF_NO("a condition reads a column of an outer query");
				if (bms_is_member((int) v->varno, moved))
					nm++;
				else
					no++;
			}
			if (nm > 0 && no == 0)
				movedonly = lappend(movedonly, c);
			else
				rest = lappend(rest, c);
		}
		/* the columns the groups need */
		wf_add_cols(&cols, (Node *) q->targetList, moved);
		wf_add_cols(&cols, (Node *) q->returningList, moved);
		wf_add_cols(&cols, (Node *) rest, moved);
		foreach(lc, cols)
		{
			WfCol	   *c = (WfCol *) lfirst(lc);

			if (c->attno <= 0)
				WF_NO("the statement uses a whole row of the read side or one of its system columns");
			if (c->type >= FirstGenbkiObjectId)
				WF_NO("a column of the read side has a type that is not built in");
			if (OidIsValid(c->coll) && c->coll != DEFAULT_COLLATION_OID)
				WF_NO("a column of the read side has a collation other than the default");
		}
		if (cols == NIL)
		{
			WfCol	   *c = palloc0(sizeof(WfCol));

			c->varno = 0;
			c->attno = 0;
			c->type = INT4OID;
			c->typmod = -1;
			c->coll = InvalidOid;
			cols = list_make1(c);
		}
		k = list_length(cols);
		if (k > 200)
			WF_NO("the read side has too many columns");

		{
			Index	   *krti = palloc(sizeof(Index) * nrtes);
			AttrNumber *katt = palloc(sizeof(AttrNumber) * nrtes);
			int			nk = 0;
			int			x = -1;

			while ((x = bms_next_member(chained, x)) >= 0)
			{
				krti[nk] = (Index) x;
				katt[nk] = distatt[x];
				nk++;
			}
			(void) wf_find_route(rest, krti, katt, nk, tdt, moved, &route);
		}
		w->routed = (route != NULL);

		/* the SELECT that the origin runs: the columns, then the route expression; the FROM clause and the conditions of the read side */
		sq = copyObject(q);
		sq->commandType = CMD_SELECT;
		sq->resultRelation = 0;
		sq->returningList = NIL;
		sq->hasSubLinks = false;
		sq->jointree = makeFromExpr(list_copy(move), (Node *) make_ands_explicit(movedonly));
		foreach(lc, cols)
		{
			WfCol	   *c = (WfCol *) lfirst(lc);
			Node	   *e;

			resno++;
			if (c->varno == 0)
				e = (Node *) makeConst(INT4OID, -1, InvalidOid, sizeof(int32), Int32GetDatum(1), false, true);
			else
			{
				Var		   *sv = makeVar(c->varno, c->attno, c->type, c->typmod, c->coll, 0);

				sv->varnosyn = c->synno;
				sv->varattnosyn = c->synatt;
				e = (Node *) sv;
			}
			tlist = lappend(tlist, makeTargetEntry((Expr *) e, (AttrNumber) resno, psprintf("ks_c%d", resno), false));
		}
		if (route != NULL)
		{
			resno++;
			tlist = lappend(tlist, makeTargetEntry((Expr *) copyObject(route), (AttrNumber) resno, "ks_route", false));
		}
		sq->targetList = tlist;
		nest = kingres_shard_set_transmission_modes();
		w->source_sql = pg_get_querydef(sq, false);
		kingres_shard_reset_transmission_modes(nest);
		w->ncols = k;
		w->first_param = pt.maxid + 1;

		/* the sub-select that stands for the read side in the text of the groups */
		initStringInfo(&sel);
		initStringInfo(&from);
		appendStringInfoString(&from, "ROWS FROM (");
		for (i = 1; i <= k; i++)
		{
			WfCol	   *c = (WfCol *) list_nth(cols, i - 1);

			if (i > 1)
				appendStringInfoString(&sel, ", ");
			if (c->type == TEXTOID)
				appendStringInfo(&sel, "u.c%d AS c%d", i, i);
			else
				appendStringInfo(&sel, "u.c%d::%s AS c%d", i,
								 format_type_extended(c->type, -1, FORMAT_TYPE_FORCE_QUALIFY), i);
			appendStringInfo(&from, "%spg_catalog.unnest($%d::pg_catalog.text[])", i > 1 ? ", " : "", w->first_param + i - 1);
			colnames = lappend(colnames, makeString(psprintf("c%d", i)));
		}
		appendStringInfoString(&from, ") AS u(");
		for (i = 1; i <= k; i++)
			appendStringInfo(&from, "%sc%d", i > 1 ? ", " : "", i);
		appendStringInfoChar(&from, ')');
		initStringInfo(&sql);
		appendStringInfo(&sql, "SELECT %s FROM %s", sel.data, from.data);

		ptypes2 = palloc0(sizeof(Oid) * (pt.maxid + k + 1));
		for (i = 0; i < pt.maxid; i++)
			ptypes2[i] = (i < pt.n && OidIsValid(pt.types[i])) ? pt.types[i] : TEXTOID;
		for (i = 0; i < k; i++)
			ptypes2[pt.maxid + i] = TEXTARRAYOID;
		sub = wf_parse_text(sql.data, ptypes2, pt.maxid + k, why);
		if (sub == NULL)
			return false;
		if (!kingres_shard_repart_shipped_shape(sub, NULL))
			WF_NO("the sub-select of the shipped read side does not have the shape the groups accept");

		/* the statement the groups run: the read side replaced by the sub-select */
		tq = copyObject(q);
		/*
		 * The relations that the sub-select stands for leave the statement: their entries become empty ones, so that the
		 * range table keeps its numbers and the deparser has no join or table that nothing in the tree reaches.
		 */
		{
			int			x = -1;

			while ((x = bms_next_member(moved, x)) >= 0)
			{
				RangeTblEntry *rr = makeNode(RangeTblEntry);

				rr->rtekind = RTE_RESULT;
				rr->eref = makeAlias("*RESULT*", NIL);
				lfirst(list_nth_cell(tq->rtable, x - 1)) = rr;
			}
		}
		srte = makeNode(RangeTblEntry);
		srte->rtekind = RTE_SUBQUERY;
		srte->subquery = sub;
		srte->alias = makeAlias("ks_src", colnames);
		srte->eref = makeAlias("ks_src", colnames);
		srte->inFromCl = true;
		srte->lateral = false;
		tq->rtable = lappend(tq->rtable, srte);
		rm.cols = cols;
		rm.newrti = (Index) list_length(tq->rtable);
		tq->targetList = (List *) wf_remap_mutator((Node *) tq->targetList, &rm);
		tq->returningList = (List *) wf_remap_mutator((Node *) tq->returningList, &rm);
		{
			List	   *newrest = (List *) wf_remap_mutator((Node *) rest, &rm);

			foreach(lc, tq->jointree->fromlist)
			{
				Node	   *n = (Node *) lfirst(lc);
				bool		gone = false;
				ListCell   *lm;

				foreach(lm, move)
					if (equal(n, lfirst(lm)))
						gone = true;
				if (!gone)
					fromlist = lappend(fromlist, n);
			}
			srtr = makeNode(RangeTblRef);
			srtr->rtindex = (int) rm.newrti;
			fromlist = lappend(fromlist, srtr);
			tq->jointree = makeFromExpr(fromlist, (Node *) make_ands_explicit(newrest));
		}
		nest = kingres_shard_set_transmission_modes();
		w->text = pg_get_querydef(tq, false);
		kingres_shard_reset_transmission_modes(nest);

		/* the decision of a group is made on the parse of this text: so is the origin's */
		reparsed = wf_parse_text(w->text, ptypes2, pt.maxid + k, why);
		if (reparsed == NULL)
			return false;
		if (!kingres_shard_write_fragment_analyze(reparsed, 1, w->routed ? 1 : 0, &w2, why))
			return false;
		w->rp = 1;
		return true;
	}
}
