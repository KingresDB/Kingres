// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The five operations of the snapshots of a database (contract 0.50.0, phase 23, design section 12) for the mock API. The mock follows the contract and the server:
// the part must be on to take a snapshot, the closure is acknowledged, the count limit is 409 `snapshot_limit`, a delete is confirmed with the label (or the id), and
// reads, updates and deletes work with the part off.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, ok, problem, validationFailed, type Ctx, type Handler } from './http'
import { createTask, type MockState } from './state'
import { cloneSnapshotOf } from './clonesnap'
import { extensionsOf } from './extensions'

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

const GOBACK_STEPS = [
  'Check the request',
  'Copy the snapshot while the database is open',
  'Check the open copy',
  'Record the closure',
  'Close the door',
  'Wait for quiet',
  'Copy the database',
  'Check the copy',
  'Verify',
  'Swap the names',
  'Carry the properties',
  'End the sessions on the standbys',
  'Check the catalog',
  'Open the database',
  'Finish',
]

type GoBackMethod = 'swap' | 'copy' | 'copyOpen'
const METHODS: GoBackMethod[] = ['swap', 'copy', 'copyOpen']

/** What each method costs: the same numbers the server's plan shows, from the sizes of the snapshot. */
function goBackPlan(c: Ctx): S['GoBackPlan'] {
  const settings = cloneSnapshotOf(c.s)
  if (!settings.databaseSnapshots.enabled)
    throw problem(
      'clone_snapshot_disabled',
      'Snapshots of databases are turned off (Settings, Clone and snapshots).',
    )
  const snap = snapshotOr404(c)
  const db = snap.databaseName
  const limits = limitsOf(c.s, db)
  const syncApply = c.s.databases.filter((d) => d.info.replication.durability === 'syncApply')
  const checks: S['GoBackCheck'][] = [
    {
      code: 'snapshot_not_ready',
      ok: snap.state === 'ready',
      detail:
        snap.state === 'ready'
          ? 'the snapshot exists on every group'
          : `the snapshot is ${snap.state}`,
    },
    {
      code: 'topology_changed',
      ok: !snap.cannotGoBackBecause.includes('topology_changed'),
      detail: 'the cluster is as it was when the snapshot was taken',
    },
    {
      code: 'settings_changed',
      ok: true,
      detail: 'the settings and the extensions are as they were',
    },
    { code: 'ledger_in_use', ok: true, detail: 'no ledger extension' },
    { code: 'logical_slots_present', ok: true, detail: 'no logical slot or subscription' },
    {
      code: 'database_closed',
      ok: !(c.s.closedDatabases ?? []).includes(db),
      detail: 'the database is open',
    },
    { code: 'source_busy', ok: true, detail: 'no failover, switchover or layout task' },
  ]
  const live = c.s.databases.find((d) => d.info.name === db)?.info.stats.sizeBytes || 720 * MiB
  const took = snap.takenAt ? Date.parse(snap.takenAt) : Date.now()
  const now = Date.now()
  const methods: S['GoBackMethodPlan'][] = METHODS.map((m) => {
    const refusals: S['GoBackNote'][] = []
    if (m !== 'swap' && limits.count >= limits.maxPerDatabase)
      refusals.push({
        code: 'snapshot_limit',
        detail: `the database holds ${limits.count} snapshots and databaseSnapshots.maxPerDatabase is ${limits.maxPerDatabase}: delete one first`,
      })
    if (m === 'copyOpen' && syncApply.length > 0)
      refusals.push({
        code: 'sync_apply_in_use',
        detail: `the copy while the database is open is refused when anything uses syncApply: ${syncApply.map((d) => d.info.name).join(', ')}`,
      })
    const copySeconds = m === 'swap' ? 0 : 30
    const closed = m === 'copy' ? 38 : 8
    return {
      method: m,
      available: refusals.length === 0 && checks.every((x) => x.ok),
      refusals,
      extraBytesPerServer:
        m === 'swap' ? 0 : live + snap.totalBytes / Math.max(snap.sizes.length, 1),
      extraSnapshots: m === 'swap' ? 0 : 1,
      estimatedCopySeconds: copySeconds,
      estimatedClosedSeconds: closed,
      closureAt: new Date(now + (m === 'copyOpen' ? copySeconds : 0) * 1000).toISOString(),
      snapshotAfter: m === 'swap' ? 'consumed' : 'kept',
      text:
        m === 'swap'
          ? `Snapshot #${snap.id} becomes the live database and is no longer a snapshot; nothing is copied; the database is closed for about ${closed} seconds from the moment you confirm.`
          : m === 'copy'
            ? `A full copy of snapshot #${snap.id} becomes the live database; the snapshot stays; the database is closed from the moment you confirm for about ${copySeconds} seconds while the copy is made.`
            : `A full copy of snapshot #${snap.id} is made while the database stays in use, for about ${copySeconds} seconds, then the database goes back at a closure of a few seconds; everything written until then is dropped as well. While the copy runs commits can be slower and replicas read stale data.`,
    }
  })
  return {
    snapshot: snap,
    takenAt: snap.takenAt,
    ageSeconds: Math.max(0, Math.round((now - took) / 1000)),
    checks,
    willBeEnded: { sessions: 3 },
    keptAs: {
      label: `before going back to ${snap.label || `#${snap.id}`}`.slice(0, 80),
      expiresAt: null,
    },
    methods,
    lost: [
      'Every write since the snapshot disappears from the database. It is kept in the snapshot before going back, which does not expire by itself.',
      'Sequences go back with the data.',
      'Every session on every server is ended.',
    ],
    logicalSlots: [],
    warnings: [],
  }
}

function goBack(c: Ctx): ReturnType<typeof accepted> {
  const plan = goBackPlan(c)
  const snap = plan.snapshot
  const db = snap.databaseName
  const b = (c.body ?? {}) as Partial<S['GoBackRequest']>
  const bad: { field: string; message: string; code: string }[] = []
  if (!b.method || !METHODS.includes(b.method as GoBackMethod))
    bad.push({
      field: '/method',
      message: 'must be swap, copy or copyOpen: there is no default',
      code: 'required',
    })
  if (b.confirm !== db)
    bad.push({
      field: '/confirm',
      message: 'must be the exact name of the database',
      code: 'invalid',
    })
  if (bad.length) throw validationFailed(bad)
  const failed = plan.checks.find((x) => !x.ok)
  if (failed) throw problem(failed.code, failed.detail)
  const chosen = plan.methods.find((m) => m.method === b.method)!
  const refusal = chosen.refusals[0]
  if (refusal) throw problem(refusal.code as never, refusal.detail)
  const id = (c.s.nextSnapshotId ??= 1)
  c.s.nextSnapshotId = id + 1
  const keptBytes = c.s.databases.find((d) => d.info.name === db)?.info.stats.sizeBytes || 720 * MiB
  return accepted(
    createTask(c.s, {
      kind: 'database.snapshot.revert',
      subject: { type: 'database', id: db },
      steps: GOBACK_STEPS,
      apply: () => {
        const now = new Date().toISOString()
        const list = snapshotsOf(c.s, db)
        // The snapshot that went live is consumed by swap; copy and copyOpen leave it.
        const rest = b.method === 'swap' ? list.filter((x) => x.id !== snap.id) : list
        c.s.databaseSnapshots![db] = [
          {
            ...snap,
            id,
            label: plan.keptAs.label,
            note: `The state of the database before it went back to snapshot ${snap.id}.`,
            kind: 'beforeGoBack',
            state: 'ready',
            takenAt: now,
            takenBy: c.s.session?.username ?? 'system',
            expiresAt: null,
            closedMilliseconds: 6000,
            taskId: null,
            totalBytes: keptBytes * Math.max(snap.sizes.length, 1),
            sizes: snap.sizes.map((s) => ({ ...s, bytes: keptBytes })),
            createdAt: now,
          },
          ...rest,
        ]
      },
    }),
  )
}

const CLONE_FROM_SNAPSHOT_STEPS = [
  'Check the request',
  'Plan the copy',
  'Copy the snapshot',
  'Record the closure',
  'Close the door',
  'Wait for quiet',
  'Copy the database',
  'Open the source',
  'Check the copies',
  'Make the copy new',
  'Take the final name and check again',
  'Open the database',
  'Finish',
]

// cloneDatabaseFromSnapshot (design 12.5): the clone part is on, the database and the snapshot exist, the snapshot is ready, the name is free and is one a client may choose;
// nothing is closed, so the body has no confirmation. The new database is a copy of the live database's record.
function cloneFromSnapshot(c: Ctx): ReturnType<typeof accepted> {
  if (!cloneSnapshotOf(c.s).clone.enabled)
    throw problem('clone_snapshot_disabled', 'Clone is turned off (Settings, Clone and snapshots).')
  const db = c.params.databaseName ?? ''
  const rec = c.s.databases.find((d) => d.info.name === db)
  if (!rec) throw problem('not_found', `Database "${db}" does not exist.`)
  const snap = snapshotOr404(c)
  const b = (c.body ?? {}) as Partial<S['CloneFromSnapshotRequest']>
  const bad: { field: string; message: string; code: string }[] = []
  const name = b.name ?? ''
  if (!/^[a-z_][a-z0-9_]{0,62}$/.test(name) || /^kingres_(import|clone|snap|transfer)_/.test(name))
    bad.push({ field: '/name', message: 'not a name a client may choose', code: 'invalid' })
  if (b.mode !== undefined && b.mode !== 'data' && b.mode !== 'structure')
    bad.push({ field: '/mode', message: 'must be data or structure', code: 'invalid' })
  if (bad.length) throw validationFailed(bad)
  if (snap.state !== 'ready')
    throw problem('snapshot_not_ready', `The snapshot is ${snap.state}, not ready.`)
  if (c.s.databases.some((d) => d.info.name === name))
    throw problem('already_exists', `Database "${name}" already exists.`)
  return accepted(
    createTask(c.s, {
      kind: 'database.clone',
      subject: { type: 'database', id: name },
      steps: CLONE_FROM_SNAPSHOT_STEPS,
      apply: () => {
        c.s.databases.push({
          ...rec,
          info: { ...rec.info, name },
          tables: [],
          colocations: [],
          buckets: new Map(),
        })
      },
    }),
  )
}

/** The snapshots of databases that are not in the list of databases (dropped by SQL), newest first. */
function orphans(c: Ctx): S['OrphanSnapshotList'] {
  const live = new Set(c.s.databases.map((d) => d.info.name))
  const items = Object.entries(c.s.databaseSnapshots ?? {})
    .filter(([db]) => !live.has(db))
    .flatMap(([, list]) => list)
    .map((x) => ({ ...x, canGoBack: false, cannotGoBackBecause: ['database_gone' as const] }))
    .sort((a, b) => b.id - a.id)
  return { items: items.slice(0, 50) }
}

export function snapshotHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    getDatabaseSnapshotGoBackPlan: (c) => ok(goBackPlan(c)),
    revertDatabaseToSnapshot: (c) => goBack(c),
    cloneDatabaseFromSnapshot: (c) => cloneFromSnapshot(c),
    listDatabaseSnapshots: (c) => ok(list(c)),
    listOrphanDatabaseSnapshots: (c) => ok(orphans(c)),
    // the detail adds the extensions of the database as they were at the closure (contract: getDatabaseSnapshot only)
    getDatabaseSnapshot: (c) => {
      const snap = snapshotOr404(c)
      const installed = extensionsOf(c.s).installed[snap.databaseName] ?? {}
      return ok({
        ...snap,
        extensions:
          snap.extensions ?? Object.entries(installed).map(([n, v]) => `${n} ${v.version}`),
      })
    },
    createDatabaseSnapshot: (c) => create(c),
    updateDatabaseSnapshot: (c) => ok(update(c)),
    deleteDatabaseSnapshot: (c) => remove(c),
  }
}
