// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The remedies of the console, one file per area, merged here. `remedyFor(code)` answers the step that a
// refusal with that problem code needs first (ProblemNotice shows it under the refusal), or null.
import type { Remedy, RemedyMap } from './types'
import { clusterRemedies } from './cluster'
import { dataRemedies } from './data'
import { operationsRemedies } from './operations'
import { platformRemedies } from './platform'

export type { Remedy, RemedyFix, RemedyMap } from './types'

const all: RemedyMap = {
  ...clusterRemedies,
  ...dataRemedies,
  ...operationsRemedies,
  ...platformRemedies,
}

export function remedyFor(code: string | null | undefined): Remedy | null {
  if (!code) return null
  return all[code] ?? null
}

/**
 * The remedy of a refusal, made exact for the page it was shown on: a step on a tab of the Ledger page is about one database, and
 * a refusal does not name it, so the database of the page the person is on (a database or table page, or any page with `?db=`)
 * is added as `?db=`. A remedy that already names a database, or a page that has none, is returned as it was.
 */
export function remedyForPage(
  remedy: Remedy,
  route: { name?: unknown; params?: Record<string, unknown>; query?: Record<string, unknown> },
): Remedy {
  const to = remedy.to
  if (typeof to === 'string' || !('name' in to) || to.name !== 'ledger') return remedy
  const query = (to as { query?: Record<string, unknown> }).query ?? {}
  if (typeof query.db === 'string' && query.db !== '') return remedy
  const param = route.params?.name
  const fromQuery = route.query?.db
  const database =
    route.name === 'database' || route.name === 'table' || route.name === 'atomicVisibility'
      ? typeof param === 'string'
        ? param
        : ''
      : typeof fromQuery === 'string'
        ? fromQuery
        : ''
  if (database === '') return remedy
  return { ...remedy, to: { ...to, query: { ...query, db: database } } as Remedy['to'] }
}
