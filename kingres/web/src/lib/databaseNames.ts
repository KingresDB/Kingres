// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The databases the control plane never manages (issue 82). The server answers 404 `not_found` ("No such database") to the
// per-database calls of the settings, the approximate aggregates and the feature set for these names, so the console does not ask.

/** The system databases of a cluster; the same set the server refuses (`protectedDB` of kingresd). */
export const PROTECTED_DATABASES: readonly string[] = [
  'postgres',
  'template0',
  'template1',
  'kingres_system',
]

/** Whether the control plane can be asked about the database by name (it is not one of the system databases). */
export function isAskableDatabase(name: string): boolean {
  return name !== '' && !PROTECTED_DATABASES.includes(name)
}

/** The prefixes of the databases the product makes for its own work: an import, a clone, a snapshot and the copy of an incoming transfer (the server refuses them as names). */
export const INTERNAL_DATABASE_PREFIXES: readonly string[] = [
  'kingres_import_',
  'kingres_clone_',
  'kingres_snap_',
  'kingres_transfer_',
]

/** Whether the database is one the product made for its own work: it is not offered where a person picks a database to work in or to rebalance. */
export function isInternalDatabase(name: string): boolean {
  return INTERNAL_DATABASE_PREFIXES.some((p) => name.startsWith(p))
}
