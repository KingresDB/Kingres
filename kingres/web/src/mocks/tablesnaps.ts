// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The six operations of the snapshots of a table (contract 0.43.0, phase 23, design section 14) for the mock API. The mock follows the contract and the server: the part must be
// on to plan or take one, only an ordinary table is supported, the limits are 409 `snapshot_limit`, a delete is confirmed with the label (or the id), and reads, updates and
// deletes work with the part off.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, ok, problem, validationFailed, type Ctx, type Handler } from './http'
import { createTask, type MockState } from './state'
import { cloneSnapshotOf } from './clonesnap'

type S = components['schemas']
type TableSnapshot = S['TableSnapshot']

const MiB = 1024 ** 2
const DAY_MS = 86_400_000

const CREATE_STEPS = [
  'Check the request',
  'Make the snapshot table',
  'Copy the rows',
  'Check the copy',
  'Record the snapshot',
]

const key = (db: string, schema: string, table: string): string => `${db}/${schema}.${table}`

/** The snapshots of a table, newest first. */
export function tableSnapshotsOf(
  s: MockState,
  db: string,
  schema: string,
  table: string,
): TableSnapshot[] {
  return ((s.tableSnapshots ??= {})[key(db, schema, table)] ??= [])
}

function paramsOf(c: Ctx): { db: string; schema: string; table: string } {
  return {
    db: c.params.databaseName ?? '',
    schema: c.params.schemaName ?? '',
    table: c.params.tableName ?? '',
  }
}

/** The table of the mock catalog; a table that is not there is 404. */
function tableOr404(c: Ctx): { bytes: number; rows: number; distributed: boolean } {
  const { db, schema, table } = paramsOf(c)
  const rec = c.s.databases.find((d) => d.info.name === db)
  if (!rec) throw problem('not_found', `Database "${db}" does not exist.`)
  const t = rec.tables.find((x) => x.schema === schema && x.name === table)
  if (!t) throw problem('not_found', 'The table does not exist.')
  return {
    bytes: t.sizeBytes ?? 4 * MiB,
    rows: t.estimatedRows ?? 1000,
    distributed: t.classes.some((k) => k === 'distributed' || k === 'reference'),
  }
}

function limitsOf(c: Ctx): S['TableSnapshotLimits'] {
  const { db, schema, table } = paramsOf(c)
  const s = cloneSnapshotOf(c.s).tableSnapshots
  const held = tableSnapshotsOf(c.s, db, schema, table).filter((x) => x.state !== 'failed')
  return {
    maxPerTable: s.maxPerTable,
    count: held.length,
    maxBytes: s.maxBytes,
    totalBytes: held.reduce((n, x) => n + (x.bytes ?? 0), 0),
  }
}

function needEnabled(c: Ctx): void {
  if (!cloneSnapshotOf(c.s).tableSnapshots.enabled)
    throw problem(
      'clone_snapshot_disabled',
      'Snapshots of tables are turned off (Settings, Clone and snapshots).',
    )
}

function planOf(c: Ctx): S['TableSnapshotPlan'] {
  needEnabled(c)
  const { db, schema, table } = paramsOf(c)
  const t = tableOr404(c)
  const limits = limitsOf(c)
  const refusals: S['GoBackNote'][] = []
  if (t.distributed)
    refusals.push({
      code: 'table_not_supported',
      detail: `${schema}.${table} is a distributed table; the cut across the groups that a snapshot of it needs is built in the next increment of this phase.`,
    })
  if (limits.count >= limits.maxPerTable)
    refusals.push({
      code: 'snapshot_limit',
      detail: `the table has ${limits.count} snapshots, the limit is tableSnapshots.maxPerTable (${limits.maxPerTable}): delete one first.`,
    })
  if (t.bytes > limits.maxBytes)
    refusals.push({
      code: 'snapshot_limit',
      detail: `the table is ${t.bytes} bytes, more than tableSnapshots.maxBytes (${limits.maxBytes}): take a snapshot of the database instead.`,
    })
  return {
    database: db,
    schema,
    table,
    tableClass: t.distributed ? 'distributed' : 'ordinary',
    rows: t.rows,
    bytes: t.bytes,
    cut: 'statement',
    snapshots: limits.count,
    limits,
    warnings:
      limits.count > 0
        ? [
            `the table has ${limits.count} snapshots that hold ${limits.totalBytes} bytes: every snapshot is a full copy of the rows and stays until it is deleted.`,
          ]
        : [],
    refusals,
  }
}

function snapshotOr404(c: Ctx): TableSnapshot {
  const { db, schema, table } = paramsOf(c)
  const id = Number(c.params.snapshotId)
  const found = tableSnapshotsOf(c.s, db, schema, table).find((x) => x.id === id)
  if (!found) throw problem('not_found', 'The snapshot does not exist.')
  return found
}

function create(c: Ctx): ReturnType<typeof accepted> {
  const plan = planOf(c)
  const b = (c.body ?? {}) as S['TableSnapshotRequest']
  const bad: { field: string; message: string; code: string }[] = []
  if ((b.label ?? '').length > 80)
    bad.push({ field: '/label', message: 'must be at most 80 characters', code: 'invalid' })
  if ((b.note ?? '').length > 500)
    bad.push({ field: '/note', message: 'must be at most 500 characters', code: 'invalid' })
  if (
    b.expireAfterDays !== undefined &&
    (!Number.isInteger(b.expireAfterDays) || b.expireAfterDays < 0 || b.expireAfterDays > 3650)
  )
    bad.push({ field: '/expireAfterDays', message: 'must be 0 to 3650', code: 'out_of_range' })
  if (bad.length) throw validationFailed(bad)
  const refusal = plan.refusals[0]
  if (refusal) throw problem(refusal.code as never, refusal.detail)
  const { db, schema, table } = paramsOf(c)
  const id = (c.s.nextTableSnapshotId ??= 1)
  c.s.nextTableSnapshotId = id + 1
  const days = b.expireAfterDays ?? 0
  return accepted(
    createTask(c.s, {
      kind: 'table.snapshot.create',
      subject: { type: 'table', id: key(db, schema, table) },
      steps: CREATE_STEPS,
      apply: () => {
        const now = Date.now()
        tableSnapshotsOf(c.s, db, schema, table).unshift({
          id,
          databaseName: db,
          schema,
          table,
          label: b.label ?? '',
          note: b.note ?? '',
          state: 'ready',
          tableClass: 'ordinary',
          snapshotTable: `t${id}_0123456789ab`,
          rows: plan.rows,
          bytes: plan.bytes,
          takenAt: new Date(now).toISOString(),
          takenBy: c.s.session?.username ?? 'system',
          expiresAt: days > 0 ? new Date(now + days * DAY_MS).toISOString() : null,
          taskId: null,
          canGoBack: false,
          cannotGoBackBecause: [],
          createdAt: new Date(now).toISOString(),
        })
      },
    }),
  )
}

function update(c: Ctx): TableSnapshot {
  const snap = snapshotOr404(c)
  const b = (c.body ?? {}) as Record<string, unknown>
  const bad: { field: string; message: string; code: string }[] = []
  for (const k of Object.keys(b))
    if (!['label', 'note', 'expiresAt'].includes(k))
      bad.push({ field: `/${k}`, message: 'unknown member', code: 'unknown_field' })
  if (typeof b.label === 'string' && b.label.length > 80)
    bad.push({ field: '/label', message: 'must be at most 80 characters', code: 'invalid' })
  if (typeof b.note === 'string' && b.note.length > 500)
    bad.push({ field: '/note', message: 'must be at most 500 characters', code: 'invalid' })
  if ('expiresAt' in b && b.expiresAt !== null && Number.isNaN(Date.parse(String(b.expiresAt))))
    bad.push({ field: '/expiresAt', message: 'must be a time or null', code: 'invalid' })
  if (Object.keys(b).length === 0)
    bad.push({
      field: '/',
      message: 'at least one of label, note and expiresAt is required',
      code: 'required',
    })
  if (bad.length) throw validationFailed(bad)
  if (typeof b.label === 'string') snap.label = b.label
  if (typeof b.note === 'string') snap.note = b.note
  if ('expiresAt' in b) snap.expiresAt = b.expiresAt === null ? null : String(b.expiresAt)
  return snap
}

function remove(c: Ctx): ReturnType<typeof accepted> {
  const snap = snapshotOr404(c)
  const confirm = c.url.searchParams.get('confirm') ?? ''
  const want = snap.label || String(snap.id)
  if (confirm !== want && confirm !== String(snap.id))
    throw validationFailed([
      {
        field: 'confirm',
        message: 'must be the label of the snapshot, or its id',
        code: 'invalid',
      },
    ])
  const { db, schema, table } = paramsOf(c)
  return accepted(
    createTask(c.s, {
      kind: 'table.snapshot.delete',
      subject: { type: 'snapshot', id: `table:${snap.id}` },
      steps: ['Check the snapshot', 'Drop the snapshot table', 'Remove the record'],
      apply: () => {
        if (c.s.tableSnapshots)
          c.s.tableSnapshots[key(db, schema, table)] = tableSnapshotsOf(
            c.s,
            db,
            schema,
            table,
          ).filter((x) => x.id !== snap.id)
      },
    }),
  )
}

export function tableSnapshotHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    listTableSnapshots: (c) => {
      const { db, schema, table } = paramsOf(c)
      tableOr404(c)
      return ok({ items: tableSnapshotsOf(c.s, db, schema, table), limits: limitsOf(c) })
    },
    getTableSnapshotPlan: (c) => ok(planOf(c)),
    createTableSnapshot: (c) => create(c),
    getTableSnapshot: (c) => ok(snapshotOr404(c)),
    updateTableSnapshot: (c) => ok(update(c)),
    deleteTableSnapshot: (c) => remove(c),
  }
}
