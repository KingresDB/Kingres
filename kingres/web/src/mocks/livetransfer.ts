// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The live transfer of a database (phase 24, contract 0.52.0) in the mock: the settings with their ranges and defaults, and the
// checks that the server makes of an update. This file imports no value from `state.ts`, so `state.ts` can create the state without a
// cycle.
import type { components } from '@/api/schema'

type S = components['schemas']

const MiB = 1024 * 1024
const GiB = 1024 * MiB
const TiB = 1024 * GiB

type Range = { min: number; max: number; def: number }
const ranges: Record<string, Range> = {
  maxActive: { min: 1, max: 8, def: 2 },
  copyWorkers: { min: 1, max: 16, def: 4 },
  copyMaxMBps: { min: 0, max: 10000, def: 200 },
  applyMaxTps: { min: 0, max: 100000, def: 0 },
  applyBatchRows: { min: 1, max: 10000, def: 500 },
  maxRetainedWalBytes: { min: GiB, max: TiB, def: 20 * GiB },
  maxIdleSlotMinutes: { min: 5, max: 10080, def: 1440 },
  maxTransactionBytes: { min: 64 * MiB, max: 64 * GiB, def: 8 * GiB },
  spoolQuotaBytes: { min: 256 * MiB, max: TiB, def: 10 * GiB },
  lagWarnSeconds: { min: 10, max: 86400, def: 300 },
  connectTimeoutSeconds: { min: 2, max: 120, def: 10 },
  retentionDays: { min: 1, max: 365, def: 30 },
  copyChunkBytes: { min: 16 * MiB, max: 2 * GiB, def: 256 * MiB },
  slotWaitSeconds: { min: 30, max: 3600, def: 300 },
  spoolMemBytes: { min: MiB, max: 4 * GiB, def: 64 * MiB },
  applyGroupTx: { min: 1, max: 1000, def: 100 },
  cutoverWaitMinutes: { min: 1, max: 1440, def: 30 },
  maxOutDays: { min: 1, max: 90, def: 14 },
  walFreeMinPercent: { min: 5, max: 50, def: 15 },
  slotGraceSeconds: { min: 0, max: 3600, def: 300 },
  observerTimeoutSeconds: { min: 2, max: 120, def: 15 },
  barrierWaitSeconds: { min: 5, max: 600, def: 60 },
}

/** The default `liveTransfer` setting of the mock: off, as on a cluster that never changed it. */
export function defaultLiveTransferSettings(): S['LiveTransferSettings'] {
  const numbers = Object.fromEntries(Object.entries(ranges).map(([k, r]) => [k, r.def]))
  return {
    enabled: false,
    paused: false,
    giveWay: true,
    ...numbers,
  } as S['LiveTransferSettings']
}

/** The problems of an update of the live transfer settings, as the server reports them (field and message). */
export function liveTransferErrors(
  u: Record<string, unknown>,
): { field: string; message: string }[] {
  const errors: { field: string; message: string }[] = []
  if (Object.keys(u).length === 0)
    errors.push({ field: '/liveTransfer', message: 'at least one property is required' })
  for (const [k, v] of Object.entries(u)) {
    if (k === 'enabled' || k === 'paused' || k === 'giveWay') {
      if (typeof v !== 'boolean')
        errors.push({ field: `/liveTransfer/${k}`, message: 'Say true or false.' })
      continue
    }
    const r = ranges[k]
    if (!r) {
      errors.push({ field: `/liveTransfer/${k}`, message: 'Unknown setting.' })
      continue
    }
    if (typeof v !== 'number' || !Number.isInteger(v) || v < r.min || v > r.max)
      errors.push({ field: `/liveTransfer/${k}`, message: `must be ${r.min} to ${r.max}` })
  }
  return errors
}

/** What a test of a connection finds in the mock (tests change it): the code, one of the codes of the contract. */
export const liveTest = { code: 'ok' as string }

/** The address rule of the mock: the classes that the server refuses (a loopback, link-local or unspecified literal). */
export function addressRefused(host: string): boolean {
  return /^(127\.|169\.254\.|0\.0\.0\.0$|::1$|fe80:|localhost$)/i.test(host.trim())
}

/** What the mock cluster answers to the two questions that decide the switch (tests change them): a readable key of the credential store on every server that can lead, and the transfers in an active state. `superuser` is whether the login of the target is a superuser
 * of it (a login that is not asks for the acknowledgement target_may_log_password). */
export const liveSwitches = { sealed: true, active: 0, blocked: false, superuser: true }

/** The source that the incoming preview of the mock reads: a small shop database. `liveSwitches.blocked` makes it not ready. */
export function incomingPreview(b: {
  databaseName: string
  connectionId: number
  tables?: S['LiveTransferIncomingChoice'][]
  acknowledge?: string[]
}): S['LiveTransferIncomingPreview'] {
  const choice = (name: string, kind: 'local' | 'reference' | 'distributed', column?: string) =>
    ({
      schema: 'public',
      name,
      kind,
      ...(column ? { distribution: { column, bucketCount: 128 } } : {}),
    }) as S['LiveTransferIncomingChoice']
  const row = (
    name: string,
    kind: 'local' | 'reference' | 'distributed',
    sizeBytes: number,
    hasKey: boolean,
    column?: string,
    keyColumns?: string[],
  ): S['LiveTransferIncomingTable'] => ({
    schema: 'public',
    name,
    kind,
    sizeBytes,
    hasKey,
    ...(hasKey ? { keyColumns: keyColumns ?? [column ?? 'id'] } : {}),
    proposal: choice(name, kind, column),
  })
  const items: S['LiveTransferIncomingReport']['report']['items'] = [
    {
      id: 'insert_only:public.audit_log',
      severity: 'acknowledge',
      subject: hostileReport.on ? hostileReport.text : 'public.audit_log',
      detail: hostileReport.on
        ? hostileReport.text
        : 'no key: an update or delete of this table cannot be carried; declared insert-only',
      given: (b.acknowledge ?? []).includes('insert_only:public.audit_log'),
    },
  ]
  if (blockedSource.on)
    items.unshift({
      id: 'source_not_ready',
      severity: 'blocker',
      detail: 'wal_level is replica',
      statement: 'ALTER SYSTEM SET wal_level = logical',
    })
  const canStart = items.every(
    (i) => i.severity === 'note' || (i.severity === 'acknowledge' && i.given),
  )
  return {
    report: { digest: 'mock-digest-1', items, canStart },
    sourceVersion: 170004,
    tables: [
      row('orders', 'distributed', 5 * 2 ** 30, true, 'id'),
      row('order_lines', 'distributed', 3 * 2 ** 30, true, 'order_id', ['order_id', 'line_no']),
      row('countries', 'reference', 2 ** 20, true),
      row('audit_log', 'local', 64 * 2 ** 20, false),
    ],
  }
}

/** The incoming preview is not ready while this is on (a blocker). */
export const blockedSource = { on: false }

/** Tests of hostile text: the acknowledge item of the incoming report carries this text while it is on. */
export const hostileReport = { on: false, text: `${String.fromCodePoint(0x202e)}gol_tidua.cilbup` }
