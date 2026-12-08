// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The eight operations of the snapshots of a table (contract 0.50.0, phase 23, design sections 14 and 15) for the mock API. The mock follows the contract and the server: the part must be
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

const REVERT_STEPS = [
  'Check the request',
  'Make the table for the state before',
  'Reload the table',
  'Check the table',
  'Record the going back',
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
function tableOr404(c: Ctx): {
  bytes: number
  rows: number
  klass: 'ordinary' | 'reference' | 'distributed'
  layout: 'heap' | 'columnar' | 'partitioned'
  unsupported: string
} {
  const { db, schema, table } = paramsOf(c)
  const rec = c.s.databases.find((d) => d.info.name === db)
  if (!rec) throw problem('not_found', `Database "${db}" does not exist.`)
  const t = rec.tables.find((x) => x.schema === schema && x.name === table)
  if (!t) throw problem('not_found', 'The table does not exist.')
  return {
    bytes: t.sizeBytes ?? 4 * MiB,
    rows: t.estimatedRows ?? 1000,
    klass: t.classes.includes('distributed')
      ? 'distributed'
      : t.classes.includes('reference')
        ? 'reference'
        : 'ordinary',
    layout: t.partitioning
      ? 'partitioned'
      : t.storage?.accessMethod === 'columnar'
        ? 'columnar'
        : 'heap',
    // an ordinary table may be columnar or partitioned by the user; a distributed or a reference table that is either waits for the cluster test T18
    unsupported: t.classes.includes('ledger')
      ? 'ledger'
      : (t.classes.includes('distributed') || t.classes.includes('reference')) &&
          (t.partitioning || t.storage?.accessMethod === 'columnar')
        ? 'distributed or reference table that is partitioned by the user or columnar'
        : '',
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
  if (t.unsupported === 'ledger')
    refusals.push({
      code: 'table_is_ledger',
      detail: `${schema}.${table} is under ledger control: a ledger table is never copied or reloaded.`,
    })
  else if (t.unsupported !== '')
    refusals.push({
      code: 'table_not_supported',
      detail: `${schema}.${table} is a ${t.unsupported}; a snapshot of it is not supported in this release.`,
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
    tableClass: t.unsupported !== '' ? 'other' : t.klass,
    layout: t.layout,
    rows: t.rows,
    bytes: t.bytes,
    cut: t.klass === 'distributed' ? 'barrier' : 'statement',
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
          tableClass: plan.tableClass === 'other' ? 'ordinary' : plan.tableClass,
          snapshotTable: `t${id}_0123456789ab`,
          rows: plan.rows,
          bytes: plan.bytes,
          takenAt: new Date(now).toISOString(),
          takenBy: c.s.session?.username ?? 'system',
          expiresAt: days > 0 ? new Date(now + days * DAY_MS).toISOString() : null,
          taskId: null,
          canGoBack: true,
          cannotGoBackBecause: [],
          createdAt: new Date(now).toISOString(),
        })
      },
    }),
  )
}

/** The plan of going back (design 15.2, 15.3): the refusals, the lock and its estimate, the kept state and what is lost. */
function goBackPlanOf(c: Ctx, snap: TableSnapshot, keepBefore: boolean): S['TableGoBackPlan'] {
  needEnabled(c)
  const { schema, table } = paramsOf(c)
  const t = tableOr404(c)
  const limits = limitsOf(c)
  const refusals: S['GoBackNote'][] = []
  if (snap.state !== 'ready')
    refusals.push({
      code: 'snapshot_not_ready',
      detail: `snapshot ${snap.id} is ${snap.state}: only a snapshot that is ready can be gone back to.`,
    })
  if (t.unsupported === 'ledger')
    refusals.push({
      code: 'table_is_ledger',
      detail: `${schema}.${table} is under ledger control: a ledger table is never copied or reloaded.`,
    })
  else if (t.unsupported !== '')
    refusals.push({
      code: 'table_not_supported',
      detail: `${schema}.${table} is a ${t.unsupported}; a snapshot of it is not supported in this release.`,
    })
  else if (snap.tableClass !== t.klass)
    refusals.push({
      code: 'table_changed',
      detail: `${schema}.${table} is a ${t.klass} table now and was a ${snap.tableClass} table when the snapshot was taken.`,
    })
  if (keepBefore && limits.count >= limits.maxPerTable)
    refusals.push({
      code: 'snapshot_limit',
      detail: `the table has ${limits.count} snapshots, the limit is tableSnapshots.maxPerTable (${limits.maxPerTable}), and the state before is kept as one: delete a snapshot, or go back without keeping the state before.`,
    })
  const scope = t.klass === 'ordinary' ? 'local' : 'everywhere'
  const rate = (scope === 'local' ? 100 : 25) * MiB
  const estimate = Math.ceil((t.bytes * (keepBefore ? 2 : 1)) / rate) + 1
  const s = cloneSnapshotOf(c.s).tableSnapshots
  return {
    snapshot: {
      ...snap,
      canGoBack: refusals.length === 0,
      cannotGoBackBecause: refusals.map((r) => r.code),
    },
    tableClass: t.unsupported !== '' ? 'other' : t.klass,
    rows: t.rows,
    bytes: t.bytes,
    snapshotRows: snap.rows,
    lock: {
      scope,
      estimatedSeconds: estimate,
      maxHoldSeconds: s.maxLockHoldSeconds,
      waitSeconds: s.lockWaitSeconds,
    },
    keepBefore: {
      enabled: keepBefore,
      extraBytes: keepBefore ? t.bytes : 0,
      extraSnapshots: keepBefore ? 1 : 0,
    },
    publications: [],
    lost: [
      `Every change made to ${schema}.${table} since the snapshot was taken is gone: rows added, changed and deleted. The rows of the snapshot take their place.`,
      `From the TRUNCATE to the commit the table is locked against every reader and writer ${scope === 'local' ? 'on this node' : 'on every node'}, for about ${estimate} seconds; they wait, and the lock is given up if it is not got in time.`,
      keepBefore
        ? `The state before is kept as a snapshot of this table, before going back to #${snap.id}, that never expires by itself and holds a full copy of the rows until it is deleted; going back to it undoes this.`
        : 'The state before is not kept: nothing can bring back the rows that are replaced.',
      'Identity and serial sequences are not rewound: the next value stays above every value that was used, so none is used for a different row. Generated columns are computed again.',
      'The statistics are rebuilt (ANALYZE) and the pages of the table are cold in memory afterwards.',
    ],
    warnings:
      scope === 'everywhere'
        ? [
            'the reload is one statement that every group runs on its own rows when the extension can ship it whole, and passes through the row router, which is slower, when it cannot (a column of a type that it does not know); the estimate of the lock uses the slower speed.',
          ]
        : [],
    refusals,
  }
}

function goBackPlan(c: Ctx): S['TableGoBackPlan'] {
  const snap = snapshotOr404(c)
  return goBackPlanOf(c, snap, c.url.searchParams.get('keepBefore') !== 'false')
}

function revert(c: Ctx): ReturnType<typeof accepted> {
  const snap = snapshotOr404(c)
  const { db, schema, table } = paramsOf(c)
  const b = (c.body ?? {}) as Record<string, unknown>
  const bad: { field: string; message: string; code: string }[] = []
  for (const k of Object.keys(b))
    if (!['confirm', 'keepBefore', 'acknowledge'].includes(k))
      bad.push({ field: `/${k}`, message: 'unknown member', code: 'unknown_field' })
  if (b.confirm !== `${schema}.${table}`)
    bad.push({
      field: '/confirm',
      message: 'must be the name of the table, schema.table',
      code: 'invalid',
    })
  if (Array.isArray(b.acknowledge) && b.acknowledge.some((a) => a !== 'tableReplaced'))
    bad.push({
      field: '/acknowledge',
      message: 'the only acknowledgement is tableReplaced',
      code: 'invalid',
    })
  if (bad.length) throw validationFailed(bad)
  const keep = b.keepBefore !== false
  const plan = goBackPlanOf(c, snap, keep)
  const refusal = plan.refusals[0]
  if (refusal) throw problem(refusal.code as never, refusal.detail)
  const t = tableOr404(c)
  const id = (c.s.nextTableSnapshotId ??= 1)
  if (keep) c.s.nextTableSnapshotId = id + 1
  return accepted(
    createTask(c.s, {
      kind: 'table.snapshot.revert',
      subject: { type: 'table', id: key(db, schema, table) },
      steps: REVERT_STEPS,
      apply: () => {
        if (!keep) return
        const now = new Date().toISOString()
        tableSnapshotsOf(c.s, db, schema, table).unshift({
          id,
          databaseName: db,
          schema,
          table,
          label: `before going back to #${snap.id}`,
          note: '',
          state: 'ready',
          tableClass: snap.tableClass,
          snapshotTable: `t${id}_0123456789ab`,
          rows: t.rows,
          bytes: t.bytes,
          takenAt: now,
          takenBy: c.s.session?.username ?? 'system',
          expiresAt: null,
          taskId: null,
          canGoBack: true,
          cannotGoBackBecause: [],
          createdAt: now,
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
    getTableSnapshotGoBackPlan: (c) => ok(goBackPlan(c)),
    revertTableToSnapshot: (c) => revert(c),
  }
}

/** The snapshots that hold a table (any state but failed or deleting), for the refusal of 14.5 and the count of the table. */
function holdingSnapshots(
  s: MockState,
  db: string,
  schema: string,
  table: string,
): TableSnapshot[] {
  return tableSnapshotsOf(s, db, schema, table).filter(
    (x) => x.state !== 'failed' && x.state !== 'deleting',
  )
}

/** The number of snapshots of a table, for `Table.snapshotCount` (absent when there is none). */
export function tableSnapshotCount(
  s: MockState,
  db: string,
  schema: string,
  table: string,
): number {
  return tableSnapshotsOf(s, db, schema, table).filter((x) => x.state !== 'failed').length
}

// The operations that change the structure or the distribution of a table (design 14.5): refused with 409 `table_has_snapshots` while the table has a snapshot, unless the request says
// `deleteSnapshots` (a member of the body, or a query parameter for the requests that have none); then the snapshots are deleted when the operation is accepted.
const STRUCTURE_OPERATIONS: OperationId[] = [
  'distributeTable',
  'undistributeTable',
  'alterTableDistribution',
  'createTablePartition',
  'attachTablePartition',
  'detachTablePartition',
  'dropTablePartition',
  'setTableStorage',
  'setPartitionStorage',
]

export function withTableSnapshotGuards(
  h: Partial<Record<OperationId, Handler>>,
): Partial<Record<OperationId, Handler>> {
  const out = { ...h }
  for (const id of STRUCTURE_OPERATIONS) {
    const inner = h[id]
    if (!inner) continue
    out[id] = (c) => {
      const { db, schema, table } = paramsOf(c)
      const held = holdingSnapshots(c.s, db, schema, table)
      if (held.length === 0 || c.url.searchParams.get('dryRun') === 'true') return inner(c)
      const body = (c.body ?? {}) as { deleteSnapshots?: unknown }
      const opted =
        body.deleteSnapshots === true || c.url.searchParams.get('deleteSnapshots') === 'true'
      if (!opted)
        throw problem(
          'table_has_snapshots',
          `The table has snapshots (${held.map((x) => x.id).join(', ')}): a snapshot is a copy with the structure the table has now, and this operation changes it. Delete the snapshots first.`,
        )
      const result = inner(c)
      c.s.tableSnapshots![key(db, schema, table)] = tableSnapshotsOf(c.s, db, schema, table).filter(
        (x) => !held.includes(x),
      )
      return result
    }
  }
  return out
}
