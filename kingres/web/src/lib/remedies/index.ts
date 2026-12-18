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

export type { Remedy, RemedyMap } from './types'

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
