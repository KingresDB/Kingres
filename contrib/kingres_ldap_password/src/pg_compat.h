/*-------------------------------------------------------------------------
 *
 * pg_compat.h
 *	  The only place of the module that knows which PostgreSQL major
 *	  version it is built for.
 *
 * One source tree builds against PostgreSQL 18 and 19 (ADR 0023): no
 * other file tests PG_VERSION_NUM.  A difference between the majors is
 * absorbed here, by a macro or an inline function with the name the rest
 * of the code uses.  At present the APIs the module uses (the JSON parser,
 * the custom variables, ldap_password_hook and ClientAuthentication_hook)
 * are the same in 18 and 19, so the file fixes the module magic and gives
 * the JSON lexer one name.
 *
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 * SPDX-License-Identifier: AGPL-3.0-only
 *
 * IDENTIFICATION
 *	  contrib/kingres_ldap_password/src/pg_compat.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_LDAP_PASSWORD_PG_COMPAT_H
#define KINGRES_LDAP_PASSWORD_PG_COMPAT_H

#include "common/jsonapi.h"

/* Module magic with a name and a version (available since PostgreSQL 18). */
#define KLP_MODULE_MAGIC() \
	PG_MODULE_MAGIC_EXT(.name = "kingres_ldap_password", .version = "0.2")

/*
 * A JSON lexer over a NUL-terminated buffer that the caller allocated
 * (stack lexer: nothing is palloc'ed that outlives the call except what the
 * parser keeps for strings, which is freed with freeJsonLexContext).
 */
#define KLP_MAKE_LEXER(lex, json, len) \
	makeJsonLexContextCstringLen((lex), (json), (len), PG_UTF8, true)

#endif							/* KINGRES_LDAP_PASSWORD_PG_COMPAT_H */
