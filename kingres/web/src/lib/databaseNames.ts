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
