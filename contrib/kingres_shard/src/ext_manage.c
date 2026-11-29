/*-------------------------------------------------------------------------
 *
 * ext_manage.c
 *	  Management of third-party extensions (phase 15, version 0.10).
 *
 * The registry that kingresd embeds is also compiled into this library
 * (ext_registry.h, generated from kingres/extensions/extensions.yaml): the
 * check at CREATE EXTENSION has to run inside PostgreSQL, before the script
 * of an extension that nobody reviewed gets a chance to run.  This file has
 *
 *	 - the lookup in the registry and the check that the ProcessUtility hook
 *	   makes before CREATE EXTENSION, ALTER EXTENSION ... UPDATE and
 *	   DROP EXTENSION ... CASCADE (KE001, KE002, KE008);
 *	 - kingres.internal_ext_apply(op, name): makes the other primaries do what
 *	   this node has just done to an extension, in the transaction of the
 *	   caller, so that the two-phase commit of DDL propagation covers every
 *	   node: the nodes are probed first (KE003 when one of them lacks the
 *	   version or has another one), and nothing is sent anywhere before every
 *	   node has answered;
 *	 - the SQL views of the registry (kingres.internal_registry(),
 *	   kingres.extension_registry_version()).
 *
 * The rows of kingres.extension_registry, the feature locks and the SQL entry
 * points (switch_extension_on/off, update_extension) are in the install
 * script; they call what is here.
 *
 * Developer setting: kingres_shard.fixture_extensions names fixture entries
 * (kingres_fx_*) that the library then treats as registry entries.  It is
 * fixed at server start, empty by default, and exists so that the seam is
 * tested without a real third-party extension in the registry.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/ext_manage.c
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/htup_details.h"
#include "access/xact.h"
#include "catalog/namespace.h"
#include "catalog/pg_authid_d.h"
#include "catalog/pg_extension.h"
#include "catalog/pg_namespace.h"
#include "utils/varlena.h"
#include "catalog/pg_type_d.h"
#include "commands/extension.h"
#include "common/cryptohash.h"
#include "common/sha2.h"
#include "executor/spi.h"
#include "fmgr.h"
#include "lib/stringinfo.h"
#include "miscadmin.h"
#include "nodes/parsenodes.h"
#include "nodes/value.h"
#include "parser/parse_func.h"
#include "storage/fd.h"
#include "storage/lmgr.h"
#include "storage/lock.h"
#include "storage/proc.h"
#include "utils/acl.h"
#include "utils/builtins.h"
#include "utils/guc.h"
#include "utils/jsonb.h"
#include "utils/json.h"
#include "utils/lsyscache.h"
#include "utils/memutils.h"
#include "utils/syscache.h"
#include "utils/varlena.h"

#include "catalog.h"
#include "ext_manage.h"
#include "ext_registry.h"
#include "forward_auth.h"
#include "kingres_shard.h"
#include "node_admin.h"
#include "node_conn.h"

PG_FUNCTION_INFO_V1(kingres_extension_registry_version);
PG_FUNCTION_INFO_V1(kingres_internal_registry);
PG_FUNCTION_INFO_V1(kingres_internal_session_forwarded);
PG_FUNCTION_INFO_V1(kingres_internal_file_digest);
PG_FUNCTION_INFO_V1(kingres_internal_ext_apply);
PG_FUNCTION_INFO_V1(kingres_internal_feature_lock);
PG_FUNCTION_INFO_V1(kingres_guarded_entry);

bool		kingres_shard_allow_unlisted_extensions = false;
char	   *kingres_shard_fixture_extensions = NULL;
static int	feature_lock_timeout = 30000;

/*
 * The proof that a CREATE EXTENSION, ALTER EXTENSION or DROP EXTENSION statement of an extension that is not KingresDB's own has passed the
 * check of the ProcessUtility hook and is about to have an effect: set by the hook after every check passed (a statement that does nothing, such
 * as DROP EXTENSION IF EXISTS of a name that is not there, or that was refused, sets nothing), read by the exclusive feature lock and by
 * internal_ext_apply, cleared by the hook when the statement has run or failed, at the end of the
 * transaction and when a sub-transaction aborts (a rolled back savepoint does not leave it behind).  The functions are executable by PUBLIC
 * because the event triggers run as the role of the statement, so without a proof that a role cannot forge they would be a way to hold the
 * lock or to make the nodes follow (review N1).
 */
static bool ext_proof = false;
static SubTransactionId ext_proof_subid = InvalidSubTransactionId;	/* the sub-transaction level that the proof belongs to */

/* the outermost statement keeps its level: a nested statement that sets the proof does not take it over (review L2) */
#define EXT_PROOF_SET() \
	do { if (!ext_proof) ext_proof_subid = GetCurrentSubTransactionId(); ext_proof = true; } while (0)

/* > 0 while kingres_guarded_entry asks the guard: the shared feature lock is taken only there (or by a superuser) */
static int	guarded_entry_depth = 0;

/* the longest wait of an operation on an extension for the actions that use a feature, in ms */
#define KS_FEATURE_LOCK_EXCLUSIVE_WAIT 5000

bool
kingres_shard_ext_proof_active(void)
{
	return ext_proof;
}

/* The proof ends with its statement: the hook calls this when the statement has been run, or has failed, whatever the event triggers did (review L5). */
void
kingres_shard_ext_proof_clear(void)
{
	ext_proof = false;
}

static void
ext_proof_xact_callback(XactEvent event, void *arg)
{
	switch (event)
	{
		case XACT_EVENT_COMMIT:
		case XACT_EVENT_PARALLEL_COMMIT:
		case XACT_EVENT_ABORT:
		case XACT_EVENT_PARALLEL_ABORT:
		case XACT_EVENT_PREPARE:
			ext_proof = false;
			guarded_entry_depth = 0;
			break;
		default:
			break;
	}
}

static void
ext_proof_subxact_callback(SubXactEvent event, SubTransactionId mySubid, SubTransactionId parentSubid, void *arg)
{
	/*
	 * The proof belongs to the sub-transaction level in which the statement runs.  An abort of a deeper level (a caught error in the script or in a trigger of
	 * the statement) leaves it; the abort of its own level ends the statement, and a level that commits hands it to its parent (review L2).
	 */
	if (!ext_proof || ext_proof_subid != mySubid)
		return;
	if (event == SUBXACT_EVENT_ABORT_SUB)
		ext_proof = false;
	else if (event == SUBXACT_EVENT_COMMIT_SUB)
		ext_proof_subid = parentSubid;
}

/* The extensions of KingresDB itself: they have their own install paths and are not entries of the registry. */
static const char *const own_extensions[] = {
	"kingres_shard", "kingres_columnar", "kingres_ledger", "kingres_timepart", "kingres_sketch", NULL
};

/*
 * Fixture entries.  They are in no list that is shipped: kingres_shard.fixture_extensions has to name them.  Each one is
 * a pure SQL extension of t/fixtures (found through extension_control_path).  Fields as in ext_registry.h.
 */
static const KsExtVersions fx_versions[] = {
	{18, "1.0", "1.0,1.1"},
	{19, "1.0", "1.0,1.1"},
};

static const KsExtEntry ks_ext_fixtures[] = {
	{"kingres_fx_pure", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_PURETYPES, false, "1.0", false, "", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_dep", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_PURETYPES, false, "1.0", false, "", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_lock", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_CONFLICTING, false, "1.0", false, "", "", "", "", "", "sharding,moves", "sharding", "", "", "", 2, fx_versions},
	{"kingres_fx_lockcol", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_CONFLICTING, false, "1.0", false, "", "", "", "", "", "columnar", "columnar", "", "", "", 2, fx_versions},
	{"kingres_fx_mapgroup", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_MAP_GROUP, KS_EXT_CLASS_PURETYPES, false, "1.0", false, "", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_cascade", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_PURETYPES, false, "1.0", false, "", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_cascade2", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_PURETYPES, false, "1.0", false, "", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_catch", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_PURETYPES, false, "1.0", false, "", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_lockreq", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_PURETYPES, false, "1.0", false, "", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_nosu", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_PURETYPES, false, "1.0", false, "", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_am", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_PURETYPES | KS_EXT_CLASS_INDEXMETHODS, false, "1.0", false, "", "", "", "", "", "", "", "kingres_fx_btree", "kingres_fx_mood", "kingres_fx.knob,kingres_fx.other_knob", 2, fx_versions},
	{"kingres_fx_node", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_PER_NODE, KS_EXT_CLASS_PURETYPES | KS_EXT_CLASS_INDEXMETHODS, false, "1.0", false, "", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_hook", KS_EXT_SUPPORTED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_PURETYPES | KS_EXT_CLASS_PRELOAD, false, "1.0", true, "kingres_columnar", "", "", "", "", "", "", "", "", "", 2, fx_versions},
	{"kingres_fx_refused", KS_EXT_REFUSED, KS_EXT_PLACEMENT_EVERYWHERE, KS_EXT_CLASS_REFUSED, false, "", false, "", "KE002", "Fixture of the tests: a refused entry.", "sharding", "kingres_fx_refused_*", "", "", "", "", "", 0, NULL},
};

#define KS_EXT_FIXTURE_COUNT (sizeof(ks_ext_fixtures) / sizeof(ks_ext_fixtures[0]))

/*
 * Is this a session that another node of the cluster opened, so that what it does was checked and is propagated by its origin?  The claim
 * is proved by a token.  A node that is not part of a cluster has no secret and believes the claim, which is harmless for the objects of
 * the cluster (there are none) but must not let a role that is not a superuser make an extension past the registry (review L2): there the
 * claim counts only for a superuser session.
 */
static bool
ext_session_exempt(void)
{
	if (!kingres_shard_session_forwarded())
		return false;
	return kingres_shard_session_verified() || superuser_arg(GetSessionUserId());
}

static bool
is_own_extension(const char *name)
{
	int			i;

	for (i = 0; own_extensions[i] != NULL; i++)
		if (strcmp(own_extensions[i], name) == 0)
			return true;
	return false;
}

/* Is the comma separated list "list" holding the exact item? */
static bool
list_has_item(const char *list, const char *item)
{
	size_t		n = strlen(item);
	const char *p = list;

	while (p != NULL && *p != '\0')
	{
		const char *e = strchr(p, ',');
		size_t		len = e != NULL ? (size_t) (e - p) : strlen(p);

		if (len == n && strncmp(p, item, n) == 0)
			return true;
		if (e == NULL)
			break;
		p = e + 1;
	}
	return false;
}

static bool
fixture_enabled(const char *name)
{
	return kingres_shard_fixture_extensions != NULL && kingres_shard_fixture_extensions[0] != '\0' &&
		list_has_item(kingres_shard_fixture_extensions, name);
}

/* The name matches a pattern of a refused entry: exactly, or by the prefix before a trailing '*'. */
static bool
refuses_name(const KsExtEntry *e, const char *name)
{
	const char *p = e->also_refuses;

	while (p != NULL && *p != '\0')
	{
		const char *end = strchr(p, ',');
		size_t		len = end != NULL ? (size_t) (end - p) : strlen(p);

		if (len > 0 && p[len - 1] == '*')
		{
			if (strncmp(name, p, len - 1) == 0)
				return true;
		}
		else if (strlen(name) == len && strncmp(name, p, len) == 0)
			return true;
		if (end == NULL)
			break;
		p = end + 1;
	}
	return false;
}

/* The entry of the registry for an extension name, or NULL: the entry itself, or a refused entry that refuses the name too. */
static const KsExtEntry *
ext_lookup(const char *name)
{
	size_t		i;

	for (i = 0; i < KS_EXT_REGISTRY_COUNT; i++)
		if (strcmp(ks_ext_registry[i].name, name) == 0)
			return &ks_ext_registry[i];
	for (i = 0; i < KS_EXT_FIXTURE_COUNT; i++)
		if (fixture_enabled(ks_ext_fixtures[i].name) && strcmp(ks_ext_fixtures[i].name, name) == 0)
			return &ks_ext_fixtures[i];
	for (i = 0; i < KS_EXT_REGISTRY_COUNT; i++)
		if (ks_ext_registry[i].status == KS_EXT_REFUSED && refuses_name(&ks_ext_registry[i], name))
			return &ks_ext_registry[i];
	for (i = 0; i < KS_EXT_FIXTURE_COUNT; i++)
		if (fixture_enabled(ks_ext_fixtures[i].name) && ks_ext_fixtures[i].status == KS_EXT_REFUSED &&
			refuses_name(&ks_ext_fixtures[i], name))
			return &ks_ext_fixtures[i];
	return NULL;
}

/* The versions that the registry lists for a major (a comma separated list), or NULL. */
static const char *
versions_for_major(const KsExtEntry *e, int major)
{
	int			i;

	for (i = 0; i < e->n_versions; i++)
		if (e->versions[i].major == major)
			return e->versions[i].versions;
	return NULL;
}

static bool
version_listed(const KsExtEntry *e, int major, const char *version)
{
	const char *v = versions_for_major(e, major);

	return v != NULL && list_has_item(v, version);
}

static void
refuse_entry(const KsExtEntry *e, const char *name)
{
	ereport(ERROR,
			(errcode(ERRCODE_KINGRES_EXT_REFUSED),
			 errmsg("extension \"%s\" is not supported: %s", name, e->reason[0] != '\0' ? e->reason : "the registry refuses it"),
			 e->overlaps[0] != '\0' ? errdetail("It overlaps %s of KingresDB.", e->overlaps) : 0,
			 errhint("A refused extension cannot be switched on, and no setting changes that.")));
}

static void
refuse_unlisted(const char *name)
{
	ereport(ERROR,
			(errcode(ERRCODE_KINGRES_EXT_NOT_LISTED),
			 errmsg("extension \"%s\" is not in the list of supported extensions", name),
			 errhint("See SELECT * FROM kingres.supported_extensions. Ask an administrator to add it to the registry, "
					 "or, as a superuser, SET kingres_shard.allow_unlisted_extensions = on to make it on this node only (it is then unmanaged).")));
}

static void
refuse_version(const KsExtEntry *e, const char *name, const char *version)
{
	const char *listed = versions_for_major(e, kingres_shard_server_major());

	ereport(ERROR,
			(errcode(ERRCODE_KINGRES_EXT_NOT_LISTED),
			 errmsg("version \"%s\" of extension \"%s\" is not in the registry for PostgreSQL %d", version, name, kingres_shard_server_major()),
			 errhint("The registry lists: %s.", listed != NULL ? listed : "no version of this major")));
}

/* The value of the option "defname" of a statement, or NULL. */
static const char *
option_string(List *options, const char *defname)
{
	ListCell   *lc;

	foreach(lc, options)
	{
		DefElem    *de = lfirst_node(DefElem, lc);

		if (strcmp(de->defname, defname) == 0 && de->arg != NULL)
			return strVal(de->arg);
	}
	return NULL;
}

/*
 * The registry check cannot be trusted when kingres_shard is installed and its schema is not closed (a superuser made it writable by others, or gave it
 * away): an extension that nobody reviewed would be made, changed or taken apart without it (review L1, L-d).  name NULL: any extension that is not
 * KingresDB's own.
 */
static void
refuse_if_untrusted(const char *name)
{
	if ((name == NULL || !is_own_extension(name)) && kingres_shard_catalog_untrusted())
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
				 errmsg("the registry of extensions cannot be trusted: the schema \"" KINGRES_SHARD_SCHEMA "\" is not owned by a superuser, or lets a role that is not a superuser create objects in it"),
				 errhint("A superuser has to give the schema to a superuser and REVOKE CREATE ON SCHEMA " KINGRES_SHARD_SCHEMA " FROM PUBLIC before an extension is made, changed or updated.")));
}

/*
 * The name of a library as shared_preload_libraries and pg_proc.probin may spell it: without "$libdir/" and without the suffix of shared libraries, so that
 * "$libdir/pgaudit", "pgaudit" and "pgaudit.so" are one library.
 */
char *
kingres_shard_normalize_library(const char *lib)
{
	const char *p = lib;
	char	   *s;
	size_t		n;
	size_t		sl = strlen(DLSUFFIX);

	if (strncmp(p, "$libdir/", 8) == 0)
		p += 8;
	s = pstrdup(p);
	n = strlen(s);
	if (n > sl && strcmp(s + n - sl, DLSUFFIX) == 0)
		s[n - sl] = '\0';
	return s;
}

/* Is the library in a shared_preload_libraries value (names compared as kingres_shard_normalize_library spells them)? */
bool
kingres_shard_preload_has(const char *list, const char *lib)
{
	char	   *copy = pstrdup(list != NULL ? list : "");
	List	   *items = NIL;
	ListCell   *lc;
	char	   *want = kingres_shard_normalize_library(lib);

	if (!SplitIdentifierString(copy, ',', &items))
		return false;
	foreach(lc, items)
	{
		if (strcmp(kingres_shard_normalize_library((const char *) lfirst(lc)), want) == 0)
			return true;
	}
	return false;
}

/* The first library of the entry that a shared_preload_libraries value lacks, or NULL. */
static const char *
missing_preload_library(const KsExtEntry *e, const char *list)
{
	char	   *want;
	char	   *tok;

	if (!e->needs_preload || e->preload[0] == '\0')
		return NULL;
	want = pstrdup(e->preload);
	for (tok = strtok(want, ","); tok != NULL; tok = strtok(NULL, ","))
		if (!kingres_shard_preload_has(list, tok))
			return tok;
	return NULL;
}

/*
 * KE004: an extension that needs a preloaded library is not made on a server that has not loaded it: a promoted standby or a restarted node would run without
 * the hook or the worker.  This node is asked here, before anything runs; every other primary is asked by kingres.internal_ext_apply before it sends a
 * statement (ext_apply_body), and the standbys are checked at their registration and by check_cluster (extension_library_not_loaded).
 */
static void
refuse_if_library_not_preloaded(const KsExtEntry *e, const char *name)
{
	const char *cur = GetConfigOption("shared_preload_libraries", true, false);
	const char *lib = missing_preload_library(e, cur);

	if (lib != NULL)
		ereport(ERROR,
				(errcode(ERRCODE_KINGRES_EXT_PREREQUISITE),
				 errmsg("extension \"%s\" needs the library \"%s\" in shared_preload_libraries, and this server has not loaded it", name, lib),
				 errhint("Add the library on the Preload page (or kingres setPreloadLibraries) and restart the servers, then make the extension.")));
}

/*
 * The schema of an extension must not be one that a role other than the installer and the superusers can create objects in, or own: the script of the
 * extension runs with that schema first in its search_path, and code that calls an unqualified function or operator would find what such a role planted
 * (design, "Security", item 4; the reviews of the sharding extension S-A and S-B are the same problem).  The roles that count are the owner of the schema,
 * unless it is a superuser, the installer or pg_database_owner (a role that owns a schema can plant objects in it and then revoke its own CREATE, so the
 * ACL alone is not enough), and the holders of CREATE in its ACL: PUBLIC, and every role that is not a superuser, is not the installer and is not
 * pg_database_owner (the ACL of the schema public of PostgreSQL 15 and later gives CREATE to that role, and a role that is its member is the owner of the
 * database, which can already do what any superuser does in it).  The schema is held with a share lock while the check is made and until the end of the
 * transaction, so that it is not given away between the check and the statement; the event trigger of the extension statements asks the same question
 * again about the schema the extension really has (kingres.internal_schema_open_holder: a schema fixed by the control file, one made by CASCADE).
 * A schema that does not exist is made by the statement for the installer and has no other holder.
 */
static void
refuse_schema_open(Oid nspoid, const char *extname)
{
	HeapTuple	tup;
	Form_pg_namespace nsp;
	Datum		aclDatum;
	bool		isNull;
	Acl		   *acl;
	AclItem    *aip;
	int			i;
	char	   *sname;
	char	   *who = NULL;

	if (!OidIsValid(nspoid))
		return;
	LockDatabaseObject(NamespaceRelationId, nspoid, 0, ShareLock);
	tup = SearchSysCache1(NAMESPACEOID, ObjectIdGetDatum(nspoid));
	if (!HeapTupleIsValid(tup))
		return;
	nsp = (Form_pg_namespace) GETSTRUCT(tup);
	sname = pstrdup(NameStr(nsp->nspname));
	if (!(nsp->nspowner == GetUserId() || nsp->nspowner == ROLE_PG_DATABASE_OWNER || superuser_arg(nsp->nspowner)))
		who = psprintf("%s owns it and", GetUserNameFromId(nsp->nspowner, true));
	if (who == NULL)
	{
		aclDatum = SysCacheGetAttr(NAMESPACEOID, tup, Anum_pg_namespace_nspacl, &isNull);
		if (isNull)
			acl = acldefault(OBJECT_SCHEMA, nsp->nspowner);
		else
			acl = DatumGetAclPCopy(aclDatum);
		aip = ACL_DAT(acl);
		for (i = 0; i < ACL_NUM(acl) && who == NULL; i++)
		{
			Oid			grantee = aip[i].ai_grantee;

			if ((ACLITEM_GET_PRIVS(aip[i]) & ACL_CREATE) == 0)
				continue;
			if (grantee != ACL_ID_PUBLIC && (grantee == GetUserId() || grantee == ROLE_PG_DATABASE_OWNER || superuser_arg(grantee)))
				continue;
			who = grantee == ACL_ID_PUBLIC ? pstrdup("PUBLIC") : psprintf("%s", GetUserNameFromId(grantee, true));
		}
	}
	ReleaseSysCache(tup);
	if (who != NULL)
		ereport(ERROR,
				(errcode(ERRCODE_KINGRES_EXT_USE_REFUSED),
				 errmsg("extension \"%s\" cannot be made in schema \"%s\": %s can create objects in it", extname, sname, who),
				 errdetail("The script of the extension runs with this schema first in its search_path, so what that role creates there could be called with the privileges of the installer."),
				 errhint("Give the schema to a superuser and REVOKE CREATE ON SCHEMA %s FROM PUBLIC (and from the other roles), or make the extension in a schema that only superusers can create in.", quote_identifier(sname))));
}

/* CREATE EXTENSION ... SCHEMA s: a statement without SCHEMA is looked at by the event trigger, which knows the schema that the extension has. */
static void
refuse_schema_open_to_others(const CreateExtensionStmt *ce)
{
	const char *schema = option_string(ce->options, "schema");

	if (schema != NULL)
		refuse_schema_open(get_namespace_oid(schema, true), ce->extname);
}

/*
 * The settings that the registry says to forward (the entries and the enabled fixtures), as a list of names; built once for the backend.
 */
const List *
kingres_shard_ext_forwarded_settings(void)
{
	static List *names = NIL;
	static bool built = false;
	size_t		i;

	if (built)
		return names;
	for (i = 0; i < KS_EXT_REGISTRY_COUNT + KS_EXT_FIXTURE_COUNT; i++)
	{
		const KsExtEntry *e = i < KS_EXT_REGISTRY_COUNT ? &ks_ext_registry[i] : &ks_ext_fixtures[i - KS_EXT_REGISTRY_COUNT];
		char	   *copy;
		char	   *tok;

		if (i >= KS_EXT_REGISTRY_COUNT && !fixture_enabled(e->name))
			continue;
		if (e->status == KS_EXT_REFUSED || e->forwarded_settings[0] == '\0')
			continue;
		copy = pstrdup(e->forwarded_settings);
		for (tok = strtok(copy, ","); tok != NULL; tok = strtok(NULL, ","))
		{
			ListCell   *lc;
			bool		have = false;

			foreach(lc, names)
				have = have || strcmp((const char *) lfirst(lc), tok) == 0;
			if (!have)
			{
				MemoryContext old = MemoryContextSwitchTo(TopMemoryContext);

				names = lappend(names, pstrdup(tok));
				MemoryContextSwitchTo(old);
			}
		}
		pfree(copy);
	}
	built = true;
	return names;
}

void
kingres_shard_ext_precheck(Node *parsetree)
{
	const KsCatalog *cat;
	const KsExtEntry *e;

	if (creating_extension)
		return;
	if (!IsA(parsetree, CreateExtensionStmt) && !IsA(parsetree, AlterExtensionStmt) && !IsA(parsetree, DropStmt) &&
		!IsA(parsetree, AlterObjectSchemaStmt) && !IsA(parsetree, AlterExtensionContentsStmt))
		return;
	if (IsA(parsetree, AlterObjectSchemaStmt) || IsA(parsetree, AlterExtensionContentsStmt))
	{
		const char *name;
		const char *what;

		if (IsA(parsetree, AlterObjectSchemaStmt))
		{
			AlterObjectSchemaStmt *as = (AlterObjectSchemaStmt *) parsetree;

			if (as->objectType != OBJECT_EXTENSION)
				return;
			name = strVal(as->object);
			what = "SET SCHEMA";
		}
		else
		{
			AlterExtensionContentsStmt *ac = (AlterExtensionContentsStmt *) parsetree;

			name = ac->extname;
			what = ac->action > 0 ? "ADD" : "DROP";
		}
		cat = kingres_shard_catalog();
		if (!cat->present)
		{
			if (!ext_session_exempt())
				refuse_if_untrusted(name);
			return;
		}
		if (ext_session_exempt() || is_own_extension(name))
			return;
		e = ext_lookup(name);
		if (e != NULL && e->status != KS_EXT_REFUSED)
			ereport(ERROR,
					(errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
					 errmsg("ALTER EXTENSION %s %s is not allowed for an extension that KingresDB manages", name, what),
					 errdetail("It would change this node only, and the nodes of the cluster would no longer have the same extension."),
					 errhint("Drop the extension and make it again (kingres.switch_extension_off, kingres.switch_extension_on), in the schema that you want.")));
		return;
	}
	if (IsA(parsetree, DropStmt))
	{
		DropStmt   *ds = (DropStmt *) parsetree;
		ListCell   *lc;

		bool		any = false;

		if (ds->removeType != OBJECT_EXTENSION)
			return;
		cat = kingres_shard_catalog();
		if (!cat->present)
		{
			if (ds->behavior == DROP_CASCADE && !ext_session_exempt())
				refuse_if_untrusted(NULL);
			return;
		}
		if (ext_session_exempt())
			return;
		foreach(lc, ds->objects)
		{
			const char *name = strVal(lfirst(lc));

			if (is_own_extension(name))
				continue;
			if (OidIsValid(get_extension_oid(name, true)))
				any = true;
			if (ds->behavior != DROP_CASCADE)
				continue;
			e = ext_lookup(name);
			if (e != NULL && e->status != KS_EXT_REFUSED)
				ereport(ERROR,
						(errcode(ERRCODE_KINGRES_EXT_HAS_DEPENDENTS),
						 errmsg("DROP EXTENSION %s CASCADE is not allowed for an extension that KingresDB manages", name),
						 errhint("Drop what depends on it first, or use DROP EXTENSION without CASCADE; the dependents are listed by kingres.internal_ext_dependents('%s').", name)));
		}
		if (any)
			EXT_PROOF_SET();
		return;
	}

	cat = kingres_shard_catalog();
	if (!cat->present)
	{
		/*
		 * Not "no registry to check": when kingres_shard is installed and its schema is not closed (a superuser made it writable by others, or gave
		 * it away), the check cannot be trusted, and an extension that nobody reviewed would be made without it (review L1).  Fail closed.
		 * Statements of a session of another node, and of KingresDB's own extensions, are as before.
		 */
		if (!ext_session_exempt())
			refuse_if_untrusted(IsA(parsetree, CreateExtensionStmt) ? ((CreateExtensionStmt *) parsetree)->extname
								: ((AlterExtensionStmt *) parsetree)->extname);
		return;
	}
	if (ext_session_exempt())
		return;

	if (IsA(parsetree, CreateExtensionStmt))
	{
		CreateExtensionStmt *ce = (CreateExtensionStmt *) parsetree;
		const char *version = option_string(ce->options, "new_version");

		if (is_own_extension(ce->extname))
			return;
		if (ce->if_not_exists && OidIsValid(get_extension_oid(ce->extname, true)))
			return;
		e = ext_lookup(ce->extname);
		if (e == NULL)
		{
			if (!kingres_shard_allow_unlisted_extensions)
				refuse_unlisted(ce->extname);
			refuse_schema_open_to_others(ce);
			ereport(WARNING,
					(errmsg("extension \"%s\" is not in the list of supported extensions: it is made on this node only and is unmanaged", ce->extname)));
			return;
		}
		if (e->status == KS_EXT_REFUSED)
			refuse_entry(e, ce->extname);
		if (version != NULL && !version_listed(e, kingres_shard_server_major(), version))
			refuse_version(e, ce->extname, version);
		/* an entry that locks features or needs some free is for a superuser, whatever the control file says about trusted (review L-f) */
		if ((e->locks[0] != '\0' || e->needs_free[0] != '\0') && !superuser())
			ereport(ERROR,
					(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
					 errmsg("extension \"%s\" locks or needs free features of the database: only a superuser may make it", ce->extname),
					 errhint("Ask an administrator, or use kingres.switch_extension_on() as a superuser.")));
		refuse_if_library_not_preloaded(e, ce->extname);
		refuse_schema_open_to_others(ce);
		EXT_PROOF_SET();
	}
	else
	{
		AlterExtensionStmt *ae = (AlterExtensionStmt *) parsetree;
		const char *version = option_string(ae->options, "new_version");

		if (is_own_extension(ae->extname))
			return;
		e = ext_lookup(ae->extname);
		if (e == NULL)
			return;				/* an extension that was there before the registry: node-local, unmanaged */
		if (e->status == KS_EXT_REFUSED)
			refuse_entry(e, ae->extname);
		if (version != NULL && !version_listed(e, kingres_shard_server_major(), version))
			refuse_version(e, ae->extname, version);
		{
			Oid			extoid = get_extension_oid(ae->extname, true);

			if (OidIsValid(extoid))
				refuse_schema_open(get_extension_schema(extoid), ae->extname);
		}
		EXT_PROOF_SET();
	}
}

/* ------------------------------------------------------------------------
 * Settings
 * ------------------------------------------------------------------------ */

static bool
check_fixture_extensions(char **newval, void **extra, GucSource source)
{
	char	   *copy;
	char	   *tok;

	if (*newval == NULL || (*newval)[0] == '\0')
		return true;
	copy = pstrdup(*newval);
	for (tok = strtok(copy, ", "); tok != NULL; tok = strtok(NULL, ", "))
	{
		size_t		i;
		bool		known = false;

		for (i = 0; i < KS_EXT_FIXTURE_COUNT; i++)
			known = known || strcmp(ks_ext_fixtures[i].name, tok) == 0;
		if (!known)
		{
			GUC_check_errdetail("\"%s\" is not a fixture of kingres_shard.", tok);
			pfree(copy);
			return false;
		}
	}
	pfree(copy);
	return true;
}

void
kingres_shard_ext_manage_init(void)
{
	DefineCustomBoolVariable("kingres_shard.allow_unlisted_extensions",
							 "Let a superuser make an extension that the registry does not list, on this node only.",
							 "The extension is then unmanaged: it is not copied to the other nodes, not upgraded by the cluster operation and reported by check_cluster. "
							 "A refused extension is refused whatever this says. kingresd never sets it.",
							 &kingres_shard_allow_unlisted_extensions,
							 false,
							 PGC_SUSET, GUC_NOT_IN_SAMPLE,
							 NULL, NULL, NULL);

	DefineCustomIntVariable("kingres_shard.feature_lock_timeout",
							"How long an action that uses a feature, or an extension operation, waits for the feature lock of the database.",
							"The lock is taken by every action that uses sharding or moves, shared, and by every operation on a listed extension, exclusively; "
							"a call that cannot get it within this time fails with lock_not_available instead of waiting without limit. "
							"A smaller lock_timeout of the session applies too.",
							&feature_lock_timeout,
							30000, 100, INT_MAX,
							PGC_SUSET, GUC_UNIT_MS | GUC_NOT_IN_SAMPLE,
							NULL, NULL, NULL);

	RegisterXactCallback(ext_proof_xact_callback, NULL);
	RegisterSubXactCallback(ext_proof_subxact_callback, NULL);

	DefineCustomStringVariable("kingres_shard.fixture_extensions",
							   "Developer setting: the fixture entries (kingres_fx_*) that the registry check treats as listed.",
							   "Fixed at server start, empty by default. The fixtures are pure SQL extensions of the tests of kingres_shard.",
							   &kingres_shard_fixture_extensions,
							   "",
							   PGC_POSTMASTER, GUC_NOT_IN_SAMPLE | GUC_SUPERUSER_ONLY,
							   check_fixture_extensions, NULL, NULL);
}

/* ------------------------------------------------------------------------
 * SQL: the registry as data
 * ------------------------------------------------------------------------ */

Datum
kingres_extension_registry_version(PG_FUNCTION_ARGS)
{
	PG_RETURN_TEXT_P(cstring_to_text(KINGRES_EXT_REGISTRY_REVISION));
}

Datum
kingres_internal_session_forwarded(PG_FUNCTION_ARGS)
{
	PG_RETURN_BOOL(ext_session_exempt());
}

/*
 * kingres.internal_file_digest(library text) returns text
 *
 * The SHA-256 (hexadecimal) of the file of a library in the library directory of this server, or NULL when the file is not there.  The name is the one that
 * pg_proc.probin has: "$libdir/name" or "name", with or without the suffix of shared libraries.  Only the directory of the server's own libraries is read, and
 * only a name of letters, digits, underscore, dash and dot, so the function is no way to read another file.  Superusers only (the package check of a standby
 * at its registration, and check_cluster).
 */
Datum
kingres_internal_file_digest(PG_FUNCTION_ARGS)
{
	char	   *lib = text_to_cstring(PG_GETARG_TEXT_PP(0));
	const char *name = lib;
	char		path[MAXPGPATH];
	unsigned char buf[8192];
	unsigned char sum[PG_SHA256_DIGEST_LENGTH];
	char		hex[PG_SHA256_DIGEST_LENGTH * 2 + 1];
	pg_cryptohash_ctx *ctx;
	FILE	   *fp;
	size_t		n;
	size_t		i;
	const char *p;

	if (!superuser())
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied for function internal_file_digest")));
	if (strncmp(name, "$libdir/", 8) == 0)
		name += 8;
	if (*name == '\0' || strlen(name) > 100)
		PG_RETURN_NULL();
	for (p = name; *p != '\0'; p++)
		if (!(isalnum((unsigned char) *p) || *p == '_' || *p == '-' || *p == '.'))
			PG_RETURN_NULL();
	if (strstr(name, "..") != NULL || name[0] == '.')
		PG_RETURN_NULL();
	snprintf(path, sizeof(path), "%s/%s%s", pkglib_path, name, (strlen(name) > strlen(DLSUFFIX) && strcmp(name + strlen(name) - strlen(DLSUFFIX), DLSUFFIX) == 0) ? "" : DLSUFFIX);
	fp = AllocateFile(path, "rb");
	if (fp == NULL)
		PG_RETURN_NULL();
	ctx = pg_cryptohash_create(PG_SHA256);
	if (ctx == NULL || pg_cryptohash_init(ctx) < 0)
		elog(ERROR, "could not start the SHA-256 of a library");
	while ((n = fread(buf, 1, sizeof(buf), fp)) > 0)
	{
		if (pg_cryptohash_update(ctx, buf, n) < 0)
			elog(ERROR, "could not hash a library");
	}
	FreeFile(fp);
	if (pg_cryptohash_final(ctx, sum, sizeof(sum)) < 0)
		elog(ERROR, "could not finish the SHA-256 of a library");
	pg_cryptohash_free(ctx);
	for (i = 0; i < sizeof(sum); i++)
		snprintf(hex + 2 * i, 3, "%02x", sum[i]);
	PG_RETURN_TEXT_P(cstring_to_text(hex));
}

static void
json_string_array(StringInfo buf, const char *list)
{
	const char *p = list;
	bool		first = true;

	appendStringInfoChar(buf, '[');
	while (p != NULL && *p != '\0')
	{
		const char *e = strchr(p, ',');
		size_t		len = e != NULL ? (size_t) (e - p) : strlen(p);
		char	   *item = pnstrdup(p, len);

		if (!first)
			appendStringInfoChar(buf, ',');
		first = false;
		escape_json(buf, item);
		pfree(item);
		if (e == NULL)
			break;
		p = e + 1;
	}
	appendStringInfoChar(buf, ']');
}

static void
json_entry(StringInfo buf, const KsExtEntry *e)
{
	static const char *const status_name[] = {"supported", "localOnly", "refused"};
	static const char *const placement_name[] = {"everywhere", "mapGroup", "perNode"};
	int			i;

	appendStringInfoString(buf, "{\"name\":");
	escape_json(buf, e->name);
	appendStringInfo(buf, ",\"status\":\"%s\",\"placement\":\"%s\",\"classes\":%u,\"bundled\":%s,\"testedVersion\":",
					 status_name[e->status], placement_name[e->placement], e->classes, e->bundled ? "true" : "false");
	escape_json(buf, e->tested_version);
	appendStringInfo(buf, ",\"needsPreload\":%s,\"preload\":", e->needs_preload ? "true" : "false");
	json_string_array(buf, e->preload);
	appendStringInfoString(buf, ",\"sqlstate\":");
	escape_json(buf, e->sqlstate);
	appendStringInfoString(buf, ",\"reason\":");
	escape_json(buf, e->reason);
	appendStringInfoString(buf, ",\"overlaps\":");
	escape_json(buf, e->overlaps);
	appendStringInfoString(buf, ",\"alsoRefuses\":");
	json_string_array(buf, e->also_refuses);
	appendStringInfoString(buf, ",\"locks\":");
	json_string_array(buf, e->locks);
	appendStringInfoString(buf, ",\"needsFree\":");
	json_string_array(buf, e->needs_free);
	appendStringInfoString(buf, ",\"accessMethods\":");
	json_string_array(buf, e->access_methods);
	appendStringInfoString(buf, ",\"distributionKeys\":");
	json_string_array(buf, e->distribution_keys);
	appendStringInfoString(buf, ",\"forwardedSettings\":");
	json_string_array(buf, e->forwarded_settings);
	appendStringInfoString(buf, ",\"versions\":[");
	for (i = 0; i < e->n_versions; i++)
	{
		if (i > 0)
			appendStringInfoChar(buf, ',');
		appendStringInfo(buf, "{\"major\":%d,\"default\":", e->versions[i].major);
		escape_json(buf, e->versions[i].default_version);
		appendStringInfoString(buf, ",\"versions\":");
		json_string_array(buf, e->versions[i].versions);
		appendStringInfoChar(buf, '}');
	}
	appendStringInfoString(buf, "]}");
}

/*
 * kingres.internal_registry() returns jsonb
 *
 * The entries of the compiled registry (and the fixtures that the developer setting names), as an array.
 */
Datum
kingres_internal_registry(PG_FUNCTION_ARGS)
{
	StringInfoData buf;
	size_t		i;
	bool		first = true;

	initStringInfo(&buf);
	appendStringInfoChar(&buf, '[');
	for (i = 0; i < KS_EXT_REGISTRY_COUNT; i++)
	{
		if (!first)
			appendStringInfoChar(&buf, ',');
		first = false;
		json_entry(&buf, &ks_ext_registry[i]);
	}
	for (i = 0; i < KS_EXT_FIXTURE_COUNT; i++)
	{
		if (!fixture_enabled(ks_ext_fixtures[i].name))
			continue;
		if (!first)
			appendStringInfoChar(&buf, ',');
		first = false;
		json_entry(&buf, &ks_ext_fixtures[i]);
	}
	appendStringInfoChar(&buf, ']');
	PG_RETURN_DATUM(DirectFunctionCall1(jsonb_in, CStringGetDatum(buf.data)));
}

/* ------------------------------------------------------------------------
 * The feature lock
 * ------------------------------------------------------------------------ */

/*
 * kingres.internal_feature_lock(exclusive bool, fresh bool) returns void
 *
 * The lock that orders the actions that use a feature (shared: create_distributed_table, move_bucket, ...) against the operations that
 * change what an extension locks (exclusive: CREATE / DROP EXTENSION of a listed extension, the switch functions).  It is a lock on an
 * object of the extension (the extension of kingres_shard, subid 1), not an advisory lock: an advisory lock key is visible to every
 * login (pg_advisory_lock), and a login that took it could stall every action of the database.  The wait is bounded
 * (kingres_shard.feature_lock_timeout, or a smaller lock_timeout of the session) and its failure says what was waited for.
 *
 * The exclusive side is for the event triggers of the extension statements (the hook has seen one in this transaction) and for a
 * superuser.
 *
 * fresh says that the caller reads data after the lock and needs the latest committed state (the registry, what a feature has in use).  A
 * transaction with one snapshot (REPEATABLE READ, SERIALIZABLE) would read what was true before it waited, which is the race that the lock
 * exists to close, so it is refused (25001, as the other entry points that depend on a fresh read do) instead of being let through on stale data.
 */
Datum
kingres_internal_feature_lock(PG_FUNCTION_ARGS)
{
	bool		exclusive = PG_GETARG_BOOL(0);
	bool		fresh = PG_GETARG_BOOL(1);
	Oid			extoid;
	int			saved = LockTimeout;
	int			wait = feature_lock_timeout;
	MemoryContext oldcxt = CurrentMemoryContext;

	if (!superuser() && (exclusive ? (!ext_proof || creating_extension) : guarded_entry_depth == 0))
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied for function internal_feature_lock"),
				 errdetail("The exclusive feature lock is taken by the event triggers of CREATE EXTENSION, ALTER EXTENSION and DROP EXTENSION of a listed extension, the shared one by the entry points that use a feature, and both by a superuser.")));
	if (fresh && IsolationUsesXactSnapshot())
		ereport(ERROR,
				(errcode(ERRCODE_ACTIVE_SQL_TRANSACTION),
				 errmsg("this action must run in a READ COMMITTED transaction"),
				 errdetail("It reads what other sessions committed while it waited for the feature lock, which the snapshot of a REPEATABLE READ or SERIALIZABLE transaction does not show."),
				 errhint("Run it in a READ COMMITTED transaction.")));
	extoid = get_extension_oid("kingres_shard", true);
	if (!OidIsValid(extoid))
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
				 errmsg("the extension kingres_shard is not installed in this database")));

	/*
	 * The exclusive side (the switch-on of an extension) waits for the actions that use a feature for a few seconds only: while it waits, every new action
	 * that uses a feature queues behind it, so a long wait would stop the database.  It fails with the error below and the caller repeats it.
	 */
	if (exclusive && wait > KS_FEATURE_LOCK_EXCLUSIVE_WAIT)
		wait = KS_FEATURE_LOCK_EXCLUSIVE_WAIT;
	if (saved > 0 && saved < wait)
		wait = saved;
	LockTimeout = wait;
	PG_TRY();
	{
		LockDatabaseObject(ExtensionRelationId, extoid, 1, exclusive ? ExclusiveLock : ShareLock);
	}
	PG_CATCH();
	{
		ErrorData  *edata;

		LockTimeout = saved;
		MemoryContextSwitchTo(oldcxt);
		edata = CopyErrorData();
		if (edata->sqlerrcode == ERRCODE_LOCK_NOT_AVAILABLE)
		{
			FlushErrorState();
			FreeErrorData(edata);
			ereport(ERROR,
					(errcode(ERRCODE_LOCK_NOT_AVAILABLE),
					 errmsg("could not get the feature lock of this database within %d ms", wait),
					 errdetail("An extension is being switched on or off, or an action that uses a feature of KingresDB (a table made with sharding, a columnar relation, a sketch, a ledger table) is running in a transaction that has not ended and holds the lock; an operation on an extension waits at most %d ms, so that the new actions do not queue behind it.", KS_FEATURE_LOCK_EXCLUSIVE_WAIT),
					 errhint("Try again later; kingres_shard.feature_lock_timeout sets how long a call waits.")));
		}
		ReThrowError(edata);
	}
	PG_END_TRY();
	LockTimeout = saved;
	PG_RETURN_VOID();
}

/* ------------------------------------------------------------------------
 * The guarded entry points
 * ------------------------------------------------------------------------ */

/*
 * kingres_guarded_entry
 *
 * The body of the seven entry points of kingres_shard that use a feature (create_distributed_table, create_reference_table, their _concurrently
 * forms, distribute_schema, move_bucket, split_bucket) after version 0.10: the function that a role calls asks kingres.internal_feature_guard(feature)
 * (KE007 when an extension locks the feature) and then runs the function that holds the work, kingres.internal_<name>_body, with the same arguments and
 * the same session.  The body is called through the function manager, which does not look at its EXECUTE privilege, so the body can be closed to every
 * role (a role that was granted EXECUTE on the old function has it on this one and not on the body, and so cannot skip the guard by calling the body)
 * while the roles that may call the entry point still can.  The feature is named by the entry point.
 */
Datum
kingres_guarded_entry(PG_FUNCTION_ARGS)
{
	Oid			fn = fcinfo->flinfo->fn_oid;
	char	   *name = get_func_name(fn);
	char	   *nsp = get_namespace_name(get_func_namespace(fn));
	const char *feature;
	Oid			textarg = TEXTOID;
	Oid			guard;
	Oid			body;
	Oid			bodyargs[FUNC_MAX_ARGS];
	Oid		   *argtypes;
	int			nargs;
	int			i;
	FmgrInfo	finfo;
	LOCAL_FCINFO(call, FUNC_MAX_ARGS);
	Datum		result;

	if (name == NULL || nsp == NULL)
		elog(ERROR, "kingres_guarded_entry: the function is not known");
	if (strcmp(name, "move_bucket") == 0 || strcmp(name, "split_bucket") == 0)
		feature = "moves";
	else if (strcmp(name, "create_distributed_table") == 0 || strcmp(name, "create_reference_table") == 0 ||
			 strcmp(name, "create_distributed_table_concurrently") == 0 || strcmp(name, "create_reference_table_concurrently") == 0 ||
			 strcmp(name, "distribute_schema") == 0)
		feature = "sharding";
	else
		elog(ERROR, "kingres_guarded_entry: \"%s\" is not an entry point that uses a feature", name);

	guard = LookupFuncName(list_make2(makeString(nsp), makeString("internal_feature_guard")), 1, &textarg, false);
	guarded_entry_depth++;
	PG_TRY();
	{
		(void) OidFunctionCall1(guard, CStringGetTextDatum(feature));
	}
	PG_FINALLY();
	{
		guarded_entry_depth--;
	}
	PG_END_TRY();

	(void) get_func_signature(fn, &argtypes, &nargs);
	if (nargs > FUNC_MAX_ARGS)
		elog(ERROR, "kingres_guarded_entry: too many arguments");
	for (i = 0; i < nargs; i++)
		bodyargs[i] = argtypes[i];
	body = LookupFuncName(list_make2(makeString(nsp), makeString(psprintf("internal_%s_body", name))), nargs, bodyargs, false);

	fmgr_info(body, &finfo);
	InitFunctionCallInfoData(*call, &finfo, nargs, fcinfo->fncollation, fcinfo->context, fcinfo->resultinfo);
	for (i = 0; i < nargs; i++)
		call->args[i] = fcinfo->args[i];
	result = FunctionCallInvoke(call);
	fcinfo->isnull = call->isnull;
	return result;
}

/* ------------------------------------------------------------------------
 * The other nodes follow
 * ------------------------------------------------------------------------ */

typedef struct ApplyTarget
{
	int			node_id;
	char	   *host;
	int			port;
	KsConn	   *kc;
} ApplyTarget;

/*
 * Where a node is: for a superuser in the DETAIL of the error, for everybody else in the server log only (a role that triggers an operation on an
 * extension must not read the addresses of the other nodes from the message, review L7).
 */
static int
node_address_detail(const ApplyTarget *t)
{
	if (superuser())
		return errdetail("Node %d is %s:%d.", t->node_id, t->host, t->port);
	return errdetail_log("Node %d is %s:%d.", t->node_id, t->host, t->port);
}

static int
compare_apply_targets(const ListCell *a, const ListCell *b)
{
	const ApplyTarget *x = (const ApplyTarget *) lfirst(a);
	const ApplyTarget *y = (const ApplyTarget *) lfirst(b);

	return x->node_id - y->node_id;
}

/* One text value of the first row of a SPI query with one text parameter, or NULL. */
static char *
spi_text(MemoryContext cxt, const char *sql, const char *param, int col)
{
	Oid			argtypes[1] = {TEXTOID};
	Datum		values[1];
	char	   *out = NULL;

	values[0] = CStringGetTextDatum(param);
	if (SPI_execute_with_args(sql, 1, argtypes, values, NULL, true, 1) != SPI_OK_SELECT)
		elog(ERROR, "kingres_shard: the catalog of extensions could not be read");
	if (SPI_processed == 1)
	{
		char	   *v = SPI_getvalue(SPI_tuptable->vals[0], SPI_tuptable->tupdesc, col);

		if (v != NULL)
			out = MemoryContextStrdup(cxt, v);
	}
	return out;
}

/* The question that each node answers before anything is sent: is the version there, and what does the node have now? */
#define KS_EXT_PROBE_SQL \
	"SELECT (SELECT count(*) FROM pg_catalog.pg_available_extension_versions WHERE name OPERATOR(pg_catalog.=) $1 AND version OPERATOR(pg_catalog.=) $2)::pg_catalog.text, " \
	"(SELECT e.extversion FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) $1), " \
	"(SELECT n.nspname FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) e.extnamespace WHERE e.extname OPERATOR(pg_catalog.=) $1)::pg_catalog.text, " \
	"(SELECT count(*) FROM pg_catalog.pg_namespace n WHERE n.nspname OPERATOR(pg_catalog.=) $3)::pg_catalog.text"

/*
 * May this session ask for the other nodes to follow?  See kingres_internal_ext_apply.
 */
static bool
ext_apply_trusted(const char *name, bool do_drop)
{
	Oid			extoid;
	HeapTuple	tup;
	bool		ok = false;

	if (superuser())
		return true;
	/* not while a script runs: the legitimate callers are the event triggers, after it (an extension with superuser = false has a script that runs as the role) */
	if (!ext_proof || creating_extension)
		return false;
	if (do_drop)
		return true;
	extoid = get_extension_oid(name, true);
	if (!OidIsValid(extoid))
		return false;
	tup = SearchSysCache1(EXTENSIONOID, ObjectIdGetDatum(extoid));
	if (HeapTupleIsValid(tup))
	{
		ok = TransactionIdIsCurrentTransactionId(HeapTupleHeaderGetXmin(tup->t_data));
		ReleaseSysCache(tup);
	}
	return ok;
}

/*
 * kingres.internal_ext_apply(op text, name text) returns int
 *
 * op is 'create', 'update' or 'drop'.  The local node has just done it (this is called from the event triggers of the
 * install script, in the transaction of the statement); the function reads what the extension is here and makes every
 * other active primary the same, in the same transaction: the commit of that transaction is the two-phase commit of
 * DDL propagation.  The answer is the number of nodes that were changed.
 *
 * It sends nothing for an unmanaged or own extension, nothing for a placement on the map group only, and nothing from a
 * session of another node.  Every node is asked first (the version must be available there, KE003; for a drop nothing may
 * depend on the extension there, KE008); only then is a statement sent.
 */
static Datum
ext_apply_body(PG_FUNCTION_ARGS)
{
	char	   *op = text_to_cstring(PG_GETARG_TEXT_PP(0));
	char	   *name = text_to_cstring(PG_GETARG_TEXT_PP(1));
	const KsCatalog *cat;
	const KsExtEntry *e;
	char	   *version = NULL;
	char	   *schema = NULL;
	List	   *targets = NIL;
	ListCell   *lc;
	char	   *stmt;
	char	   *stmt_noschema = NULL;
	bool		relocatable = false;
	int			changed = 0;
	MemoryContext callercxt;
	bool		do_create = strcmp(op, "create") == 0;
	bool		do_update = strcmp(op, "update") == 0;
	bool		do_drop = strcmp(op, "drop") == 0;

	if (!do_create && !do_update && !do_drop)
		ereport(ERROR, (errcode(ERRCODE_INVALID_PARAMETER_VALUE), errmsg("unknown operation \"%s\"", op)));

	cat = kingres_shard_catalog();
	if (!cat->present || cat->local_node_id == 0 || ext_session_exempt() || is_own_extension(name))
		PG_RETURN_INT32(0);

	/*
	 * Who may make the other nodes follow: a superuser, or the event trigger of an extension statement of this transaction (the hook has seen it;
	 * the extension row was made or changed here, or for a drop the statement is the proof).  Any other role would lock the catalog and open
	 * a transaction on every node with each call (review M2).
	 */
	if (!ext_apply_trusted(name, do_drop))
		ereport(ERROR,
				(errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
				 errmsg("permission denied for function internal_ext_apply"),
				 errdetail("It is called by the event triggers of CREATE EXTENSION, ALTER EXTENSION and DROP EXTENSION of a listed extension, and by a superuser.")));

	e = ext_lookup(name);
	if (e == NULL)
	{
		if (!kingres_shard_allow_unlisted_extensions && !do_drop)
			refuse_unlisted(name);
		PG_RETURN_INT32(0);		/* unmanaged: it exists on this node only */
	}
	/* a refused extension is never made or changed; one that was there before the registry may be dropped (on every node) */
	if (e->status == KS_EXT_REFUSED && !do_drop)
		refuse_entry(e, name);

	callercxt = CurrentMemoryContext;
	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	version = spi_text(callercxt, "SELECT e.extversion FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) $1", name, 1);
	{
		char	   *rel = spi_text(callercxt, "SELECT e.extrelocatable::pg_catalog.text FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) $1", name, 1);

		relocatable = rel != NULL && strcmp(rel, "true") == 0;
	}
	schema = spi_text(callercxt, "SELECT n.nspname::pg_catalog.text FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) e.extnamespace "
					  "WHERE e.extname OPERATOR(pg_catalog.=) $1", name, 1);
	SPI_finish();

	if (do_drop)
	{
		if (version != NULL)
			ereport(ERROR, (errmsg("extension \"%s\" still exists on this node", name)));
	}
	else
	{
		if (version == NULL)
			ereport(ERROR, (errmsg("extension \"%s\" does not exist on this node", name)));
		if (!version_listed(e, kingres_shard_server_major(), version))
			refuse_version(e, name, version);
	}

	/* Only the map group primary runs cluster operations, as for the other DDL. */
	kingres_shard_require_map_group();
	if (e->placement == KS_EXT_PLACEMENT_MAP_GROUP)
		PG_RETURN_INT32(0);

	kingres_shard_lock_catalog();
	cat = kingres_shard_catalog();
	foreach(lc, cat->nodes)
	{
		KsNode	   *n = (KsNode *) lfirst(lc);
		ApplyTarget *t;

		if (n->node_id == cat->local_node_id || !n->is_active || !n->is_primary)
			continue;
		t = palloc0(sizeof(ApplyTarget));
		t->node_id = n->node_id;
		t->host = pstrdup(n->host);
		t->port = n->port;
		targets = lappend(targets, t);
	}
	list_sort(targets, compare_apply_targets);

	/* First every node is asked; nothing is sent before all have answered. */
	foreach(lc, targets)
	{
		ApplyTarget *t = (ApplyTarget *) lfirst(lc);
		const char *params[3];
		PGresult   *res;
		const char *have_version;

		t->kc = kingres_shard_get_conn(t->host, t->port, false, NULL);
		kingres_shard_begin_write_xact(t->kc);
		params[0] = name;
		params[1] = version != NULL ? version : "";
		params[2] = schema != NULL ? schema : "";
		res = kingres_shard_exec_params(t->kc, KS_EXT_PROBE_SQL, 3, NULL, params, true);
		if (PQntuples(res) != 1)
			ereport(ERROR,
					(errcode(ERRCODE_KINGRES_EXT_PREREQUISITE),
					 errmsg("node %d did not answer the question about extension \"%s\"", t->node_id, name),
					 node_address_detail(t)));
		have_version = PQgetisnull(res, 0, 1) ? NULL : PQgetvalue(res, 0, 1);
		if (!do_drop && strcmp(PQgetvalue(res, 0, 0), "0") == 0)
		{
			PQclear(res);
			ereport(ERROR,
					(errcode(ERRCODE_KINGRES_EXT_NODES_DIFFER),
					 errmsg("node %d does not have version %s of extension \"%s\"", t->node_id, version, name),
						 node_address_detail(t),
					 errhint("Finish the package upgrade on every server first. Nothing was changed on any node.")));
		}
		if (do_update && have_version == NULL)
		{
			PQclear(res);
			ereport(ERROR,
					(errcode(ERRCODE_KINGRES_EXT_NODES_DIFFER),
					 errmsg("node %d does not have extension \"%s\"", t->node_id, name),
						 node_address_detail(t),
					 errhint("Make the extension on every node before it is updated. Nothing was changed on any node.")));
		}
		if (do_create && have_version != NULL && strcmp(have_version, version) != 0)
		{
			char	   *seen = pstrdup(have_version);

			PQclear(res);
			ereport(ERROR,
					(errcode(ERRCODE_KINGRES_EXT_NODES_DIFFER),
					 errmsg("node %d has extension \"%s\" at version %s and this node has %s", t->node_id, name, seen, version),
						 node_address_detail(t),
					 errhint("Bring the nodes to one version first. Nothing was changed on any node.")));
		}
		if (do_create && e->needs_preload)
		{
			PGresult   *pl = kingres_shard_exec_params(t->kc, "SELECT pg_catalog.current_setting('shared_preload_libraries')", 0, NULL, NULL, true);
			const char *lib = NULL;

			if (PQntuples(pl) != 1)
			{
				PQclear(pl);
				PQclear(res);
				ereport(ERROR,
						(errcode(ERRCODE_KINGRES_EXT_PREREQUISITE),
						 errmsg("node %d did not tell its shared_preload_libraries, so extension \"%s\" is not made", t->node_id, name),
						 node_address_detail(t)));
			}
			lib = missing_preload_library(e, PQgetvalue(pl, 0, 0));
			if (lib != NULL)
			{
				char	   *missing = pstrdup(lib);

				PQclear(pl);
				PQclear(res);
				ereport(ERROR,
						(errcode(ERRCODE_KINGRES_EXT_PREREQUISITE),
						 errmsg("extension \"%s\" needs the library \"%s\" in shared_preload_libraries, and node %d has not loaded it", name, missing, t->node_id),
						 node_address_detail(t),
						 errhint("Add the library on the Preload page and restart the servers, then make the extension. Nothing was changed on any node.")));
			}
			PQclear(pl);
		}
		if (do_drop && have_version != NULL)
		{
			PGresult   *dep;
			const char *dp[1];

			dp[0] = name;
			dep = kingres_shard_exec_params(t->kc,
											"SELECT (pg_catalog.jsonb_array_length(" KINGRES_SHARD_SCHEMA ".internal_ext_dependents($1)->'objects'))::pg_catalog.text",
											1, NULL, dp, true);
			if (PQntuples(dep) == 1 && strcmp(PQgetvalue(dep, 0, 0), "0") != 0)
			{
				char	   *n_deps = pstrdup(PQgetvalue(dep, 0, 0));

				PQclear(dep);
				PQclear(res);
				ereport(ERROR,
						(errcode(ERRCODE_KINGRES_EXT_HAS_DEPENDENTS),
						 errmsg("extension \"%s\" is used by %s objects on node %d", name, n_deps, t->node_id),
						 node_address_detail(t),
						 errhint("Nothing depends on it must be true on every node before it is dropped; there is no CASCADE.")));
			}
			PQclear(dep);
		}
		PQclear(res);
	}

	/* Then every node does it, in the transaction of this session. */
	if (do_create)
	{
		stmt = psprintf("CREATE EXTENSION %s VERSION %s SCHEMA %s", quote_identifier(name), quote_literal_cstr(version),
						quote_identifier(schema));
		stmt_noschema = psprintf("CREATE EXTENSION %s VERSION %s", quote_identifier(name), quote_literal_cstr(version));
	}
	else if (do_update)
		stmt = psprintf("ALTER EXTENSION %s UPDATE TO %s", quote_identifier(name), quote_literal_cstr(version));
	else
		stmt = psprintf("DROP EXTENSION %s", quote_identifier(name));

	foreach(lc, targets)
	{
		ApplyTarget *t = (ApplyTarget *) lfirst(lc);
		PGresult   *res;
		const char *params[3];
		bool		skip = false;
		bool		schema_there = false;

		params[0] = name;
		params[1] = version != NULL ? version : "";
		params[2] = schema != NULL ? schema : "";
		res = kingres_shard_exec_params(t->kc, KS_EXT_PROBE_SQL, 3, NULL, params, true);
		schema_there = PQntuples(res) == 1 && strcmp(PQgetvalue(res, 0, 3), "0") != 0;
		if (PQntuples(res) == 1 && !PQgetisnull(res, 0, 1))
		{
			const char *have = PQgetvalue(res, 0, 1);

			/* already as wanted (a node that got the extension with add_node, a repeated call) */
			skip = (!do_drop && version != NULL && strcmp(have, version) == 0);
		}
		else if (do_drop)
			skip = true;
		PQclear(res);
		if (!skip)
		{
			/*
			 * An extension that fixes its schema in the control file makes it itself; for one that is relocatable the schema is made first
			 * (this node has it).  A schema that is not there on the node is never named in a statement that needs it to exist.
			 */
			if (do_create && !schema_there && relocatable)
				kingres_shard_exec_ddl(t->kc, psprintf("CREATE SCHEMA %s", quote_identifier(schema)));
			kingres_shard_exec_ddl(t->kc, (do_create && !schema_there && !relocatable) ? stmt_noschema : stmt);
			changed++;
		}
		/* the registry row of the node follows what the node has now */
		{
			PGresult   *rr;
			const char *rp[1];

			rp[0] = name;
			rr = kingres_shard_exec_params(t->kc, "SELECT " KINGRES_SHARD_SCHEMA ".internal_ext_sync($1)", 1, NULL, rp, true);
			PQclear(rr);
		}
	}
	PG_RETURN_INT32(changed);
}

Datum
kingres_internal_ext_apply(PG_FUNCTION_ARGS)
{
	bool		saved = kingres_shard_hide_addresses;
	Datum		result = (Datum) 0;

	/* the messages of the node sessions name a node by its id for a role that is not a superuser (review L-g) */
	kingres_shard_hide_addresses = !superuser();
	PG_TRY();
	{
		result = ext_apply_body(fcinfo);
	}
	PG_FINALLY();
	{
		kingres_shard_hide_addresses = saved;
	}
	PG_END_TRY();
	return result;
}

/* ------------------------------------------------------------------------
 * A new node gets the managed extensions (add_node)
 * ------------------------------------------------------------------------ */

static void
new_node_exec(PGconn *conn, const char *sql, const char *host, int port, const char *what)
{
	PGresult   *res = kingres_shard_bounded_exec(conn, sql, true);

	if (res == NULL)
		ereport(ERROR,
				(errcode(ERRCODE_CONNECTION_FAILURE),
				 errmsg("the new node %s:%d stopped answering while %s", host, port, what)));
	if (PQresultStatus(res) != PGRES_COMMAND_OK && PQresultStatus(res) != PGRES_TUPLES_OK)
	{
		char	   *msg = pstrdup(PQresultErrorMessage(res));
		int			state = kingres_shard_result_sqlstate(res);

		PQclear(res);
		ereport(ERROR,
				(errcode(state != 0 ? state : ERRCODE_KINGRES_EXT_PREREQUISITE),
				 errmsg("the new node %s:%d refused a statement while %s", host, port, what),
				 errdetail_internal("%s", kingres_shard_scrub_conn_error(msg))));
	}
	PQclear(res);
}

/*
 * Does the new node belong to a cluster already (kingres_shard is there and has a local node or a distributed table)?  The error is the one that
 * add_node gives after it has made kingres_shard on the node.
 */
static void
new_node_refuse_member(PGconn *conn, const char *host, int port)
{
	PGresult   *res = kingres_shard_bounded_exec(conn, "SELECT pg_catalog.count(*) FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) 'kingres_shard'", true);
	bool		installed;

	if (res == NULL || PQresultStatus(res) != PGRES_TUPLES_OK || PQntuples(res) != 1)
		ereport(ERROR,
				(errcode(ERRCODE_KINGRES_EXT_PREREQUISITE),
				 errmsg("the new node %s:%d did not answer the question about kingres_shard", host, port),
				 errdetail_internal("%s", res != NULL ? kingres_shard_scrub_conn_error(pstrdup(PQresultErrorMessage(res))) : "no answer")));
	installed = strcmp(PQgetvalue(res, 0, 0), "0") != 0;
	PQclear(res);
	if (!installed)
		return;
	res = kingres_shard_bounded_exec(conn,
									 "SELECT (SELECT pg_catalog.count(*) FROM " KINGRES_SHARD_SCHEMA ".local_node) OPERATOR(pg_catalog.+) (SELECT pg_catalog.count(*) FROM " KINGRES_SHARD_SCHEMA ".dist_table)", true);
	if (res == NULL || PQresultStatus(res) != PGRES_TUPLES_OK || PQntuples(res) != 1)
		ereport(ERROR,
				(errcode(ERRCODE_KINGRES_EXT_PREREQUISITE),
				 errmsg("the new node %s:%d did not answer the question about its cluster", host, port)));
	if (strcmp(PQgetvalue(res, 0, 0), "0") != 0)
	{
		PQclear(res);
		ereport(ERROR,
				(errcode(ERRCODE_OBJECT_NOT_IN_PREREQUISITE_STATE),
				 errmsg("node %s:%d already belongs to a cluster", host, port)));
	}
	PQclear(res);
}

/*
 * kingres_shard_ext_new_node_install
 *
 * add_node of a primary: before anything else is made on the new node, every managed extension of the registry that has a placement beyond the
 * map group is made there, at the version and in the schema that this node has, in dependency order (the order in which they were installed
 * here).  A node that lacks the version, or has another one, is refused with KE003 before the node has changed anything but its own list of
 * extensions: the work is one transaction of the new node.  Returns the names, for kingres_shard_ext_new_node_record() once kingres_shard is
 * on the node.
 */
List *
kingres_shard_ext_new_node_install(const char *host, int port)
{
	MemoryContext callercxt = CurrentMemoryContext;
	List	   *names = NIL;
	List	   *versions = NIL;
	List	   *schemas = NIL;
	List	   *relocs = NIL;
	uint64		i;
	char	   *err = NULL;
	PGconn	   *conn;
	ListCell   *l1;
	ListCell   *l2;
	ListCell   *l3;
	ListCell   *l4;

	if (SPI_connect() != SPI_OK_CONNECT)
		elog(ERROR, "SPI_connect failed");
	if (SPI_execute("SELECT r.name::pg_catalog.text, r.version, r.schema_name::pg_catalog.text, e.extrelocatable::pg_catalog.text FROM " KINGRES_SHARD_SCHEMA ".extension_registry r "
					"JOIN pg_catalog.pg_extension e ON e.extname OPERATOR(pg_catalog.=) r.name "
					"WHERE r.state OPERATOR(pg_catalog.=) 'managed' ORDER BY r.installed_at, r.name", true, 0) != SPI_OK_SELECT)
		elog(ERROR, "kingres_shard: the registry of extensions could not be read");
	for (i = 0; i < SPI_processed; i++)
	{
		MemoryContext old = MemoryContextSwitchTo(callercxt);
		char	   *n = SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 1);
		const KsExtEntry *e = ext_lookup(n);

		if (e != NULL && e->status != KS_EXT_REFUSED && e->placement != KS_EXT_PLACEMENT_MAP_GROUP)
		{
			names = lappend(names, pstrdup(n));
			versions = lappend(versions, SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 2));
			schemas = lappend(schemas, SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 3));
			relocs = lappend(relocs, SPI_getvalue(SPI_tuptable->vals[i], SPI_tuptable->tupdesc, 4));
		}
		MemoryContextSwitchTo(old);
	}
	SPI_finish();

	if (names == NIL)
		return NIL;

	conn = kingres_shard_connect_control(host, port, &err);
	if (conn == NULL)
		ereport(ERROR,
				(errcode(ERRCODE_SQLCLIENT_UNABLE_TO_ESTABLISH_SQLCONNECTION),
				 errmsg("could not connect to node %s:%d", host, port),
				 errdetail_internal("%s", err ? err : ""),
				 errhint("The managed extensions of the cluster are made on a new node before anything else.")));
	/*
	 * A node that already belongs to a cluster is refused before anything is changed on it: the extensions are committed on the node at the end of
	 * this function, and add_node checks the same thing later, after kingres_shard is made there (review M4).
	 */
	PG_TRY();
	{
		new_node_refuse_member(conn, host, port);
	}
	PG_CATCH();
	{
		PQfinish(conn);
		PG_RE_THROW();
	}
	PG_END_TRY();
	PG_TRY();
	{
		new_node_exec(conn, "SET lc_messages = 'C'", host, port, "setting the language of the messages");
		new_node_exec(conn, "BEGIN", host, port, "starting the transaction of the extensions");
		forfour(l1, names, l2, versions, l3, schemas, l4, relocs)
		{
			const char *name = (const char *) lfirst(l1);
			const char *version = (const char *) lfirst(l2);
			const char *schema = (const char *) lfirst(l3);
			bool		relocatable = strcmp((const char *) lfirst(l4), "true") == 0;
			PGresult   *res;
			char	   *probe;
			int			avail;
			char	   *have = NULL;

			probe = psprintf("SELECT (SELECT count(*) FROM pg_catalog.pg_available_extension_versions WHERE name OPERATOR(pg_catalog.=) %s AND version OPERATOR(pg_catalog.=) %s), "
							 "(SELECT e.extversion FROM pg_catalog.pg_extension e WHERE e.extname OPERATOR(pg_catalog.=) %s)",
							 quote_literal_cstr(name), quote_literal_cstr(version), quote_literal_cstr(name));
			res = kingres_shard_bounded_exec(conn, probe, true);
			if (res == NULL || PQresultStatus(res) != PGRES_TUPLES_OK || PQntuples(res) != 1)
				ereport(ERROR,
						(errcode(ERRCODE_KINGRES_EXT_PREREQUISITE),
						 errmsg("the new node %s:%d did not answer the question about extension \"%s\"", host, port, name)));
			avail = atoi(PQgetvalue(res, 0, 0));
			if (!PQgetisnull(res, 0, 1))
				have = pstrdup(PQgetvalue(res, 0, 1));
			PQclear(res);
			if (have != NULL)
			{
				if (strcmp(have, version) != 0)
					ereport(ERROR,
							(errcode(ERRCODE_KINGRES_EXT_NODES_DIFFER),
							 errmsg("the new node %s:%d has extension \"%s\" at version %s and this node has %s", host, port, name, have, version),
							 errhint("Bring the new node to the version of the cluster, or drop the extension there.")));
				continue;
			}
			if (avail == 0)
				ereport(ERROR,
						(errcode(ERRCODE_KINGRES_EXT_PREREQUISITE),
						 errmsg("the new node %s:%d does not have version %s of extension \"%s\"", host, port, version, name),
						 errhint("Install the package of the extension on the new node first (the same files as on the other servers).")));
			if (relocatable)
				new_node_exec(conn, psprintf("CREATE SCHEMA IF NOT EXISTS %s", quote_identifier(schema)), host, port, psprintf("making the schema of extension \"%s\"", name));
			new_node_exec(conn,
						  relocatable ? psprintf("CREATE EXTENSION %s VERSION %s SCHEMA %s", quote_identifier(name), quote_literal_cstr(version), quote_identifier(schema))
						  : psprintf("CREATE EXTENSION %s VERSION %s", quote_identifier(name), quote_literal_cstr(version)),
						  host, port, psprintf("making extension \"%s\"", name));
		}
		new_node_exec(conn, "COMMIT", host, port, "committing the extensions");
	}
	PG_CATCH();
	{
		PQfinish(conn);
		PG_RE_THROW();
	}
	PG_END_TRY();
	PQfinish(conn);
	return names;
}

/* After kingres_shard is on the new node: its registry rows say what it has. */
void
kingres_shard_ext_new_node_record(KsConn *kc, List *names)
{
	ListCell   *lc;

	foreach(lc, names)
	{
		const char *rp[1];
		PGresult   *rr;

		rp[0] = (const char *) lfirst(lc);
		rr = kingres_shard_exec_params(kc, "SELECT " KINGRES_SHARD_SCHEMA ".internal_ext_sync($1)", 1, NULL, rp, true);
		PQclear(rr);
	}
}
