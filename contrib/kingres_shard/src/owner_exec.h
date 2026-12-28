/*-------------------------------------------------------------------------
 *
 * owner_exec.h
 *	  Statements that copy rows into a table of a user run as the owner of
 *	  that table (owner_exec.c).
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/owner_exec.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_OWNER_EXEC_H
#define KINGRES_SHARD_OWNER_EXEC_H

#include "postgres.h"

#include "executor/spi.h"

typedef struct KsOwnerExec
{
	Oid			save_userid;
	int			save_sec;
	int			guc_nest;
	const char *statement;		/* what was armed before this one, if anything */
	bool		armed;
	Oid			owner;
	Oid			checker;
	int			sec;
} KsOwnerExec;

extern void kingres_shard_owner_exec_init(void);
/* Arm: the next statement that is analyzed runs as the owner of relid. */
extern void kingres_shard_owner_exec_begin(KsOwnerExec *st, Oid relid, const char *statement);
extern void kingres_shard_owner_exec_end(KsOwnerExec *st);
/* Raise if the armed statement was not switched; call after it has run. */
extern void kingres_shard_owner_exec_check(void);
/* The text of the statement that runs this way now, or NULL. */
extern const char *kingres_shard_owner_exec_statement(void);

/* Open a read-only SPI cursor whose statement is planned as the owner of relid. */
extern Portal kingres_shard_owner_cursor_open(Oid relid, const char *query, int nargs, Oid *types, Datum *values);

#endif							/* KINGRES_SHARD_OWNER_EXEC_H */
