// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The five operations of the snapshots of a database (contract 0.43.0, phase 23, design section 12) for the mock API. The mock follows the contract and the server:
// the part must be on to take a snapshot, the closure is acknowledged, the count limit is 409 `snapshot_limit`, a delete is confirmed with the label (or the id), and
// reads, updates and deletes work with the part off.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, ok, problem, validationFailed, type Ctx, type Handler } from './http'
import { createTask, type MockState } from './state'
import { cloneSnapshotOf } from './clonesnap'

type S = components['schemas']
type Snapshot = S['DatabaseSnapshot']

const MiB = 1024 ** 2
const DAY_MS = 86_400_000

const SNAPSHOT_STEPS = [
  'Check the request',
  'Plan the copy',
  'Record the closure',
  'Close the door',
  'Wait for quiet',
  'Copy the database',
  'Open the source',
  'Record the snapshot',
]

/** The snapshots of a database, newest first. */
export function snapshotsOf(s: MockState, db: string): Snapshot[] {
  return ((s.databaseSnapshots ??= {})[db] ??= [])
}

function limitsOf(s: MockState, db: string): S['DatabaseSnapshotLimits'] {
  const d = cloneSnapshotOf(s).databaseSnapshots
  const held = snapshotsOf(s, db).filter((x) => x.state !== 'failed')
  return {
    maxPerDatabase: d.maxPerDatabase,
    count: held.length,
    maxBytesPercent: d.maxBytesPercent,
    totalBytes: held.reduce((n, x) => n + x.totalBytes, 0),
  }
}

function snapshotOr404(c: Ctx): Snapshot {
  const db = c.params.databaseName ?? ''
  const id = Number(c.params.snapshotId)
  const found = snapshotsOf(c.s, db).find((x) => x.id === id)
  if (!found) throw problem('not_found', 'The snapshot does not exist.')
  return found
}

function list(c: Ctx): S['DatabaseSnapshotList'] {
  const db = c.params.databaseName ?? ''
  if (!c.s.databases.some((d) => d.info.name === db) && snapshotsOf(c.s, db).length === 0)
    throw problem('not_found', `Database "${db}" does not exist.`)
  return { items: snapshotsOf(c.s, db), limits: limitsOf(c.s, db) }
}

function create(c: Ctx): ReturnType<typeof accepted> {
  const settings = cloneSnapshotOf(c.s)
  if (!settings.databaseSnapshots.enabled)
    throw problem(
      'clone_snapshot_disabled',
      'Snapshots of databases are turned off (Settings, Clone and snapshots).',
    )
  const db = c.params.databaseName ?? ''
  const rec = c.s.databases.find((d) => d.info.name === db)
  if (!rec) throw problem('not_found', `Database "${db}" does not exist.`)
  const b = (c.body ?? {}) as S['DatabaseSnapshotRequest']
  const bad: { field: string; message: string; code: string }[] = []
  if ((b.label ?? '').length > 80)
    bad.push({ field: '/label', message: 'must be at most 80 characters', code: 'invalid' })
  if ((b.note ?? '').length > 500)
    bad.push({ field: '/note', message: 'must be at most 500 characters', code: 'invalid' })
  if (b.acknowledgeClosure !== true)
    bad.push({ field: '/acknowledgeClosure', message: 'must be true', code: 'required' })
  if (
    b.expireAfterDays !== undefined &&
    (!Number.isInteger(b.expireAfterDays) || b.expireAfterDays < 0 || b.expireAfterDays > 3650)
  )
    bad.push({ field: '/expireAfterDays', message: 'must be 0 to 3650', code: 'out_of_range' })
  if (bad.length) throw validationFailed(bad)
  if ((c.s.closedDatabases ?? []).includes(db))
    throw problem('database_closed', 'The database is closed by another task.')
  const limits = limitsOf(c.s, db)
  if (limits.count >= limits.maxPerDatabase)
    throw problem(
      'snapshot_limit',
      `The database holds ${limits.count} snapshots and databaseSnapshots.maxPerDatabase is ${limits.maxPerDatabase}: delete one first.`,
    )
  const id = (c.s.nextSnapshotId ??= 1)
  c.s.nextSnapshotId = id + 1
  const days = b.expireAfterDays ?? settings.databaseSnapshots.expireAfterDays
  const bytes = rec.info.stats.sizeBytes || 720 * MiB
  const task = createTask(c.s, {
    kind: 'database.snapshot.create',
    subject: { type: 'database', id: db },
    steps: SNAPSHOT_STEPS,
    apply: () => {
      const now = Date.now()
      snapshotsOf(c.s, db).unshift({
        id,
        databaseName: db,
        label: b.label ?? '',
        note: b.note ?? '',
        kind: 'manual',
        state: 'ready',
        takenAt: new Date(now).toISOString(),
        takenBy: c.s.session?.username ?? 'system',
        expiresAt: days > 0 ? new Date(now + days * DAY_MS).toISOString() : null,
        closedMilliseconds: 4200,
        taskId: null,
        sizes: c.s.servers.map((srv, i) => ({
          groupId: i + 1,
          instanceId: i + 1,
          serverId: srv.id,
          bytes,
        })),
        totalBytes: bytes * c.s.servers.length,
        topology: {
          groups: c.s.servers.length,
          servers: c.s.servers.map((srv) => srv.id),
          catalogTerm: 1,
        },
        canGoBack: true,
        cannotGoBackBecause: [],
        createdAt: new Date(now).toISOString(),
      })
    },
  })
  return accepted(task)
}

function update(c: Ctx): Snapshot {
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
  const db = snap.databaseName
  return accepted(
    createTask(c.s, {
      kind: 'database.snapshot.delete',
      subject: { type: 'snapshot', id: `db:${snap.id}` },
      steps: ['Check the snapshot', 'Drop the copies', 'Remove the record'],
      apply: () => {
        if (c.s.databaseSnapshots)
          c.s.databaseSnapshots[db] = snapshotsOf(c.s, db).filter((x) => x.id !== snap.id)
      },
    }),
  )
}

export function snapshotHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    listDatabaseSnapshots: (c) => ok(list(c)),
    getDatabaseSnapshot: (c) => ok(snapshotOr404(c)),
    createDatabaseSnapshot: (c) => create(c),
    updateDatabaseSnapshot: (c) => ok(update(c)),
    deleteDatabaseSnapshot: (c) => remove(c),
  }
}
