// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Mirrors (phase 25, contract 0.55.0) in the mock: the cluster settings with their ranges and defaults (the keys, ranges and defaults of
// `cdcsettings` in the control plane), the checks that the server makes of an update, and the switches that tests turn. This file imports
// no value from `state.ts`, so `state.ts` can create the settings without a cycle.
import type { components } from '@/api/schema'

type S = components['schemas']

const MiB = 1024 * 1024
const GiB = 1024 * MiB
const TiB = 1024 * GiB

type Range = { min: number; max: number; def: number }
const ranges: Record<string, Range> = {
  maxMirrors: { min: 1, max: 16, def: 4 },
  applyGroupTx: { min: 1, max: 1000, def: 100 },
  applyBatchRows: { min: 1, max: 10000, def: 500 },
  applyMaxTps: { min: 0, max: 100000, def: 0 },
  heartbeatSeconds: { min: 10, max: 3600, def: 60 },
  frameMaxBytes: { min: MiB, max: 64 * MiB, def: 8 * MiB },
  inflightBytes: { min: 4 * MiB, max: GiB, def: 32 * MiB },
  maxTransactionBytes: { min: 64 * MiB, max: 64 * GiB, def: 8 * GiB },
  pauseDisconnectMinutes: { min: 1, max: 1440, def: 10 },
  runnerMaxRestarts: { min: 1, max: 100, def: 10 },
  cutoverWaitMinutes: { min: 1, max: 1440, def: 30 },
  retentionPassSeconds: { min: 30, max: 3600, def: 300 },
  retentionMinSeconds: { min: 3600, max: 2592000, def: 86400 },
  structurePollSeconds: { min: 10, max: 3600, def: 60 },
  guardAuditSeconds: { min: 10, max: 3600, def: 60 },
  positionFullEvery: { min: 10, max: 100000, def: 1000 },
  maxRetainedWalBytes: { min: GiB, max: TiB, def: 20 * GiB },
  lagWarnSeconds: { min: 10, max: 86400, def: 300 },
  connectTimeoutSeconds: { min: 2, max: 120, def: 10 },
  retentionDays: { min: 1, max: 365, def: 30 },
}
const groups: Record<string, Record<string, Range>> = {
  snapshot: {
    incrementalMinBytes: { min: GiB, max: 10 * TiB, def: 10 * GiB },
    chunkRows: { min: 100, max: 1000000, def: 10000 },
    maxMBps: { min: 0, max: 10000, def: 100 },
    workers: { min: 1, max: 8, def: 2 },
  },
  cutover: {
    readyMaxMinutes: { min: 1, max: 1440, def: 30 },
    quietSeconds: { min: 5, max: 600, def: 30 },
    sequenceMargin: { min: 0, max: 1000000000, def: 1000 },
    verifyWorkers: { min: 1, max: 8, def: 2 },
    maxMBps: { min: 0, max: 10000, def: 100 },
  },
  drift: {
    intervalMinutes: { min: 10, max: 10080, def: 1440 },
    rangeRows: { min: 100, max: 1000000, def: 10000 },
  },
}
const flags = ['enabled', 'paused', 'giveWay', 'guardRepair', 'requireNoOtherSuperusers']

/** The default `cdc` setting of the mock: off, as on a cluster that never changed it. */
export function defaultCdcSettings(): S['CdcSettings'] {
  const numbers = Object.fromEntries(Object.entries(ranges).map(([k, r]) => [k, r.def]))
  const nested = Object.fromEntries(
    Object.entries(groups).map(([g, rs]) => [
      g,
      Object.fromEntries(Object.entries(rs).map(([k, r]) => [k, r.def])),
    ]),
  )
  return {
    enabled: false,
    paused: false,
    giveWay: true,
    guardRepair: true,
    requireNoOtherSuperusers: false,
    ...numbers,
    ...nested,
    drift: { mode: 'off', ...(nested.drift as object) },
  } as S['CdcSettings']
}

/** The problems of an update of the mirror settings, as the server reports them (field and message). */
export function cdcSettingsErrors(
  u: Record<string, unknown>,
): { field: string; message: string }[] {
  const errors: { field: string; message: string }[] = []
  if (Object.keys(u).length === 0)
    errors.push({ field: '/cdc', message: 'at least one property is required' })
  const range = (path: string, v: unknown, r: Range) => {
    if (typeof v !== 'number' || !Number.isInteger(v) || v < r.min || v > r.max)
      errors.push({ field: path, message: `must be ${r.min} to ${r.max}` })
  }
  for (const [k, v] of Object.entries(u)) {
    if (flags.includes(k)) {
      if (typeof v !== 'boolean') errors.push({ field: `/cdc/${k}`, message: 'Say true or false.' })
      continue
    }
    if (groups[k]) {
      const g = (v ?? {}) as Record<string, unknown>
      for (const [gk, gv] of Object.entries(g)) {
        if (k === 'drift' && gk === 'mode') {
          if (gv !== 'off' && gv !== 'sample')
            errors.push({ field: '/cdc/drift/mode', message: 'must be off or sample' })
          continue
        }
        const r = groups[k]![gk]
        if (!r) errors.push({ field: `/cdc/${k}/${gk}`, message: 'Unknown setting.' })
        else range(`/cdc/${k}/${gk}`, gv, r)
      }
      continue
    }
    const r = ranges[k]
    if (!r) errors.push({ field: `/cdc/${k}`, message: 'Unknown setting.' })
    else range(`/cdc/${k}`, v, r)
  }
  return errors
}

/** The settings after an update: the nested groups are merged, a member that is not named stays. */
export function mergeCdcSettings(
  cur: S['CdcSettings'],
  u: S['CdcSettingsUpdate'],
): S['CdcSettings'] {
  const out = { ...cur } as Record<string, unknown>
  for (const [k, v] of Object.entries(u)) {
    if (v === undefined) continue
    if (groups[k])
      out[k] = { ...((cur as unknown as Record<string, object>)[k] ?? {}), ...(v as object) }
    else out[k] = v
  }
  return out as unknown as S['CdcSettings']
}

/** What a test of a source finds in the mock (tests change it): the code, `ok` or the code of the first failing check. */
export const cdcTest = { code: 'ok' as string }

/** What the mock cluster answers to the questions that decide the switch and the start (tests change them). */
export const cdcSwitches = { sealed: true, packageMissing: false }
