// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The two operations of the settings of clone and snapshot (contract 0.50.0, phase 23) for the mock API. The mock follows the contract
// and the server: the three parts are off at the start, every member of an update is optional, a member that is not in the schema or a
// value outside its range is 400 `validation_failed` (every refused field at once), and nothing is stored when one is refused.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, ok, problem, validationFailed, type Ctx, type Handler } from './http'
import { createTask, type MockState } from './state'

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

const MiB = 1024 ** 2
/** The least time between two plans of one database, as on the server (design 16.4). */
export const CLONE_PLAN_INTERVAL_MS = 10_000

/**
 * The plan of a clone (`getDatabaseClonePlan`). The mock has one primary instance on each server, on a file system that does not share
 * blocks, 1000 GiB in all and 800 GiB free; the strategy and the refusals follow the rules of the server (design 16.2, rule 7): a database
 * up to `clone.walLogBelowBytes` uses `walLog`, a bigger one a file copy; the plan is refused when less than `clone.freeSpacePercent` of the
 * disk would remain, and the plan of one database asked twice within ten seconds is 429.
 */
function clonePlan(c: Ctx): S['ClonePlan'] {
  const settings = cloneSnapshotOf(c.s)
  const forSnapshot = c.url.searchParams.get('for') === 'snapshot'
  if (forSnapshot && !settings.databaseSnapshots.enabled)
    throw problem(
      'clone_snapshot_disabled',
      'Snapshots of databases are turned off (Settings, Clone and snapshots).',
    )
  if (!forSnapshot && !settings.clone.enabled)
    throw problem('clone_snapshot_disabled', 'Clone is turned off (Settings, Clone and snapshots).')
  const name = c.params.databaseName ?? ''
  const db = c.s.databases.find((d) => d.info.name === name)
  if (!db) throw problem('not_found', `Database "${name}" does not exist.`)
  const q = c.url.searchParams
  const mode = q.get('mode') ?? 'data'
  const from = q.get('from')
  const strategy = q.get('strategy') ?? 'auto'
  if (!['data', 'structure'].includes(mode) || !['auto', 'fileCopy', 'walLog'].includes(strategy))
    throw validationFailed([
      {
        field: !['data', 'structure'].includes(mode) ? 'mode' : 'strategy',
        message: 'not an allowed value',
        code: 'unknown_value',
      },
    ])
  if (from) throw problem('not_found', 'The snapshot does not exist.')
  const last = (c.s.clonePlanAt ??= {})[name]
  const now = Date.now()
  if (last !== undefined && now - last < CLONE_PLAN_INTERVAL_MS)
    throw problem(
      'rate_limited',
      'The plan of this database was asked for less than 10 seconds ago.',
      {},
    )
  c.s.clonePlanAt[name] = now

  const cl = settings.clone
  const bytes = db.info.stats.sizeBytes || 720 * MiB
  const total = 1000 * GiB
  const free = 800 * GiB
  const refusals: S['ClonePlanNote'][] = []
  const warnings: S['ClonePlanNote'][] = []
  let worst = 0
  const servers = c.s.servers.map((srv, i) => {
    const walLog =
      strategy === 'walLog' ||
      (strategy === 'auto' && cl.strategy !== 'fileCopy' && bytes <= cl.walLogBelowBytes)
    const seconds = Math.ceil(bytes / (100 * MiB)) * 2
    worst = Math.max(worst, seconds)
    const after = free - bytes
    if (after < (total / 100) * cl.freeSpacePercent)
      refusals.push({
        code: 'insufficient_disk',
        serverId: srv.id,
        instanceId: i + 1,
        detail: `server ${srv.id}, instance ${i + 1}: ${after} bytes would be free after the copy, and ${cl.freeSpacePercent}% of the disk must remain`,
      })
    if (cl.requireSharedBlocks)
      refusals.push({
        code: 'shared_blocks_required',
        serverId: srv.id,
        instanceId: i + 1,
        detail: `clone.requireSharedBlocks is on and the copy on server ${srv.id} would not share blocks`,
      })
    return {
      serverId: srv.id,
      instances: [
        {
          instanceId: i + 1,
          groupId: i + 1,
          role: 'primary' as const,
          deviceId: `dev${i + 1}`,
          fsType: '0xef53',
          databaseBytes: bytes,
          blocksShare: 'no' as const,
          probedAt: new Date(now).toISOString(),
          strategy: walLog ? ('walLog' as const) : ('fileCopy' as const),
          method: walLog ? '' : 'copy',
          why: walLog
            ? 'blocks are not shared and the database is below clone.walLogBelowBytes'
            : 'blocks are not shared',
          fileCopyMethodEffective: 'copy',
          replayLagBytes: 0,
          freeBytesBefore: free,
          freeBytesAfterWorstCase: after,
          walFreeBytesAfterWorstCase: after,
          estimatedSeconds: seconds,
          estimateBasis: 'measured' as const,
        },
      ],
    }
  })
  if (mode === 'structure' && bytes > cl.templateMaxBytes)
    refusals.push({
      code: 'unprocessable',
      detail: `a structure-only clone copies the data first: the source is ${bytes} bytes, more than clone.templateMaxBytes (${cl.templateMaxBytes})`,
    })
  if (worst > cl.maxClosedSeconds)
    refusals.push({
      code: 'closure_deadline',
      detail: `the closed time is estimated at ${worst} seconds, more than clone.maxClosedSeconds (${cl.maxClosedSeconds})`,
    })
  return {
    mode: mode as 'data' | 'structure',
    source: name,
    from: null,
    servers,
    closure: {
      willClose: true,
      estimatedSeconds: worst,
      estimateBasis: ['measured'],
      deadlineSeconds: cl.maxClosedSeconds,
    },
    carries: [
      'tables, rows, indexes, sequences, views, functions, triggers, policies, types, comments and the grants inside the database, as they were at the closure',
      'the owner, the grants on the database, its connection limit, its comment and its settings',
    ],
    leavesOut: [
      'the cluster secret of the sharding extension: the clone gets a new one',
      'logical replication slots, subscriptions and replication origins',
    ],
    warnings,
    refusals,
  }
}

export function cloneSnapshotHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    getCloneSnapshotSettings: (c) => ok(cloneSnapshotOf(c.s)),
    updateCloneSnapshotSettings: (c) => ok(update(c)),
    getDatabaseClonePlan: (c) => ok(clonePlan(c)),
    cloneDatabase: (c) => cloneDatabase(c),
    reopenDatabase: (c) => {
      const name = c.params.databaseName ?? ''
      const closed = c.s.closedDatabases ?? []
      if (!closed.includes(name)) throw problem('not_found', 'The database is not closed.')
      return accepted(
        createTask(c.s, {
          kind: 'database.reopen',
          subject: { type: 'database', id: name },
          steps: ['Reopen the database'],
          apply: () => {
            c.s.closedDatabases = (c.s.closedDatabases ?? []).filter((n) => n !== name)
          },
        }),
      )
    },
  }
}

export type { Update as CloneSnapshotSettingsUpdate }

// cloneDatabase (phase 23, 10.1): the part is on, the source exists, the new name is free and is a name a client may choose, the closure is acknowledged and the number of the
// plan is given; the task has the thirteen steps of 10.2 (the step "Copy the snapshot" of a clone from a snapshot does nothing for a clone of the live database) and, when it ends, the new database is a copy of the source's record.
function cloneDatabase(c: Ctx): ReturnType<typeof accepted> {
  const settings = cloneSnapshotOf(c.s)
  if (!settings.clone.enabled)
    throw problem('clone_snapshot_disabled', 'Clone is turned off (Settings, Clone and snapshots).')
  const src = c.params.databaseName ?? ''
  const rec = c.s.databases.find((d) => d.info.name === src)
  if (!rec) throw problem('not_found', `Database "${src}" does not exist.`)
  const b = (c.body ?? {}) as S['CloneDatabaseRequest']
  const bad: { field: string; message: string; code: string }[] = []
  if (
    !/^[a-z_][a-z0-9_]{0,62}$/.test(b.name ?? '') ||
    /^kingres_(import|clone|snap|transfer)_/.test(b.name ?? '')
  )
    bad.push({ field: '/name', message: 'not a name a client may choose', code: 'invalid' })
  if (b.mode !== undefined && b.mode !== 'data' && b.mode !== 'structure')
    bad.push({ field: '/mode', message: 'must be data or structure', code: 'invalid' })
  if (b.acknowledgeClosure !== true)
    bad.push({ field: '/acknowledgeClosure', message: 'must be true', code: 'required' })
  if (bad.length) throw validationFailed(bad)
  if (c.s.databases.some((d) => d.info.name === b.name))
    throw problem('already_exists', `Database "${b.name}" already exists.`)
  if ((c.s.closedDatabases ?? []).includes(src))
    throw problem('database_closed', 'The database is closed by another task.')
  return accepted(
    createTask(c.s, {
      kind: 'database.clone',
      subject: { type: 'database', id: b.name },
      steps: [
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
      ],
      apply: () => {
        c.s.databases.push({
          ...rec,
          info: { ...rec.info, name: b.name },
          tables: [],
          colocations: [],
          buckets: new Map(),
        })
      },
    }),
  )
}
