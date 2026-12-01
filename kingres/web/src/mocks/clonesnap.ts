// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The two operations of the settings of clone and snapshot (contract 0.43.0, phase 23) for the mock API. The mock follows the contract
// and the server: the three parts are off at the start, every member of an update is optional, a member that is not in the schema or a
// value outside its range is 400 `validation_failed` (every refused field at once), and nothing is stored when one is refused.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { ok, validationFailed, type Ctx, type Handler } from './http'
import type { MockState } from './state'

type S = components['schemas']
type Settings = S['CloneSnapshotSettings']
type Update = S['CloneSnapshotSettingsUpdate']

const GiB = 1024 ** 3
const TiB = 1024 ** 4

/** The defaults of the contract: the three parts off. */
export function defaultCloneSnapshotSettings(): Settings {
  return {
    clone: {
      enabled: false,
      strategy: 'auto',
      fileCopyMethod: 'auto',
      walLogBelowBytes: 2 * GiB,
      requireSharedBlocks: false,
      maxClosedSeconds: 1800,
      quietSeconds: 60,
      freeSpacePercent: 15,
      maxStandbyReplaySeconds: 60,
      templateMaxBytes: 10 * GiB,
    },
    databaseSnapshots: {
      enabled: false,
      maxPerDatabase: 5,
      maxBytesPercent: 30,
      expireAfterDays: 0,
    },
    tableSnapshots: {
      enabled: false,
      maxPerTable: 3,
      maxBytes: 50 * GiB,
      lockWaitSeconds: 30,
      maxLockHoldSeconds: 600,
      maxCopySeconds: 3600,
    },
  }
}

/** Every number setting with its range (the ranges of the contract). */
export const CLONE_SNAPSHOT_RANGES: Record<string, [number, number]> = {
  'clone.walLogBelowBytes': [0, TiB],
  'clone.maxClosedSeconds': [30, 86400],
  'clone.quietSeconds': [5, 600],
  'clone.freeSpacePercent': [5, 50],
  'clone.maxStandbyReplaySeconds': [5, 3600],
  'clone.templateMaxBytes': [0, 100 * TiB],
  'databaseSnapshots.maxPerDatabase': [1, 50],
  'databaseSnapshots.maxBytesPercent': [5, 80],
  'databaseSnapshots.expireAfterDays': [0, 3650],
  'tableSnapshots.maxPerTable': [1, 20],
  'tableSnapshots.maxBytes': [1024 ** 2, 100 * TiB],
  'tableSnapshots.lockWaitSeconds': [1, 600],
  'tableSnapshots.maxLockHoldSeconds': [5, 7200],
  'tableSnapshots.maxCopySeconds': [30, 86400],
}

const ENUMS: Record<string, string[]> = {
  'clone.strategy': ['auto', 'fileCopy', 'walLog'],
  'clone.fileCopyMethod': ['auto', 'clone', 'copy'],
}

const GROUPS = ['clone', 'databaseSnapshots', 'tableSnapshots'] as const

export function cloneSnapshotOf(s: MockState): Settings {
  s.cloneSnapshot ??= defaultCloneSnapshotSettings()
  return s.cloneSnapshot
}

function update(c: Ctx): Settings {
  const cur = cloneSnapshotOf(c.s)
  const b = (c.body ?? {}) as Record<string, unknown>
  const errors: { field: string; message: string; code?: string }[] = []
  const next = structuredClone(cur) as unknown as Record<string, Record<string, unknown>>
  let any = false
  for (const [g, members] of Object.entries(b)) {
    if (!(GROUPS as readonly string[]).includes(g)) {
      errors.push({ field: `/${g}`, message: 'unknown member', code: 'unknown_field' })
      continue
    }
    any = true
    if (typeof members !== 'object' || members === null || Array.isArray(members)) {
      errors.push({ field: `/${g}`, message: 'must be an object', code: 'invalid' })
      continue
    }
    for (const [k, v] of Object.entries(members)) {
      const path = `${g}.${k}`
      const pointer = `/${g}/${k}`
      if (!(k in next[g]!)) {
        errors.push({ field: pointer, message: 'unknown member', code: 'unknown_field' })
      } else if (k === 'enabled' || k === 'requireSharedBlocks') {
        if (typeof v !== 'boolean')
          errors.push({ field: pointer, message: 'must be true or false', code: 'invalid' })
        else next[g]![k] = v
      } else if (ENUMS[path]) {
        if (typeof v !== 'string' || !ENUMS[path].includes(v))
          errors.push({
            field: pointer,
            message: `must be one of ${ENUMS[path].join(', ')}`,
            code: 'enum',
          })
        else next[g]![k] = v
      } else {
        const [lo, hi] = CLONE_SNAPSHOT_RANGES[path]!
        if (typeof v !== 'number' || !Number.isInteger(v) || v < lo || v > hi)
          errors.push({ field: pointer, message: `must be ${lo} to ${hi}`, code: 'out_of_range' })
        else next[g]![k] = v
      }
    }
  }
  if (!any && errors.length === 0)
    errors.push({
      field: '/',
      message: 'at least one group (clone, databaseSnapshots, tableSnapshots) is required',
      code: 'required',
    })
  if (errors.length) throw validationFailed(errors)
  c.s.cloneSnapshot = next as unknown as Settings
  return c.s.cloneSnapshot
}

export function cloneSnapshotHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    getCloneSnapshotSettings: (c) => ok(cloneSnapshotOf(c.s)),
    updateCloneSnapshotSettings: (c) => ok(update(c)),
  }
}

export type { Update as CloneSnapshotSettingsUpdate }
