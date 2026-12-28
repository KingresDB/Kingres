/*-------------------------------------------------------------------------
 *
 * user_code.h
 *	  Functions of roles that are not superusers run as their owner while
 *	  the extension works (user_code.c).
 *
 * SPDX-License-Identifier: AGPL-3.0-only
 * Portions Copyright (c) 2026, RooyeKhat Media Co
 *
 * IDENTIFICATION
 *	  contrib/kingres_shard/src/user_code.h
 *
 *-------------------------------------------------------------------------
 */
#ifndef KINGRES_SHARD_USER_CODE_H
#define KINGRES_SHARD_USER_CODE_H

extern void kingres_shard_user_code_init(void);
extern bool kingres_shard_user_code_needs_leader(void);

#endif							/* KINGRES_SHARD_USER_CODE_H */
