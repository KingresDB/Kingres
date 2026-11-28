/*-------------------------------------------------------------------------
 *
 * ext_manage.h
 *	  Management of third-party extensions (phase 15, version 0.10): the
 *	  compiled registry, the check at CREATE / ALTER / DROP EXTENSION, and the
 *	  statement that makes the other nodes follow in the transaction of the
 *	  caller.
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/ext_manage.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_EXT_MANAGE_H
#define KINGRES_SHARD_EXT_MANAGE_H

#include "postgres.h"

#include "nodes/nodes.h"
#include "nodes/pg_list.h"

#include "node_conn.h"

/*
 * The KE class of SQLSTATEs (design/extension-management-phase15.md, "Refusals").  None of them is retryable: the
 * same statement gives the same answer until the cluster or the registry changes.
 */
#define ERRCODE_KINGRES_EXT_NOT_LISTED MAKE_SQLSTATE('K','E','0','0','1')
#define ERRCODE_KINGRES_EXT_REFUSED MAKE_SQLSTATE('K','E','0','0','2')
#define ERRCODE_KINGRES_EXT_NODES_DIFFER MAKE_SQLSTATE('K','E','0','0','3')
#define ERRCODE_KINGRES_EXT_PREREQUISITE MAKE_SQLSTATE('K','E','0','0','4')
#define ERRCODE_KINGRES_EXT_USE_REFUSED MAKE_SQLSTATE('K','E','0','0','5')
#define ERRCODE_KINGRES_EXT_FEATURE_IN_USE MAKE_SQLSTATE('K','E','0','0','6')
#define ERRCODE_KINGRES_EXT_FEATURE_LOCKED MAKE_SQLSTATE('K','E','0','0','7')
#define ERRCODE_KINGRES_EXT_HAS_DEPENDENTS MAKE_SQLSTATE('K','E','0','0','8')

extern PGDLLIMPORT bool kingres_shard_allow_unlisted_extensions;
extern PGDLLIMPORT char *kingres_shard_fixture_extensions;

extern void kingres_shard_ext_manage_init(void);

/*
 * Called by the ProcessUtility hook before it runs a statement: refuses CREATE EXTENSION and ALTER EXTENSION ... UPDATE
 * of an extension that the registry does not list (KE001) or refuses (KE002), a version that is not listed for this
 * major (KE001), and DROP EXTENSION ... CASCADE of a listed extension (KE008).  Nothing of the extension has run yet.
 * It does nothing in a database without kingres_shard, in a session of another node, and for the extensions of
 * KingresDB itself.
 */
extern void kingres_shard_ext_precheck(Node *parsetree);

/* The proof that precheck sets for a statement that may change an extension: asked and cleared by the ProcessUtility hook around the statement. */
extern bool kingres_shard_ext_proof_active(void);
extern void kingres_shard_ext_proof_clear(void);

/* add_node of a primary: the managed extensions are made on the new node first, and recorded once kingres_shard is there. */
/* The settings that the registry says to forward to the remote session of a statement (those of the listed entries and of the enabled fixtures); names only, kept for the backend. */
extern const List *kingres_shard_ext_forwarded_settings(void);

/* Library names as shared_preload_libraries and pg_proc.probin spell them: "$libdir/x", "x" and "x.so" are one library. */
extern char *kingres_shard_normalize_library(const char *lib);
extern bool kingres_shard_preload_has(const char *list, const char *lib);

extern List *kingres_shard_ext_new_node_install(const char *host, int port);
extern void kingres_shard_ext_new_node_record(KsConn *kc, List *names);

#endif							/* KINGRES_SHARD_EXT_MANAGE_H */
