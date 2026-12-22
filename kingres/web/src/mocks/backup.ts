// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// The mock of backup and restore (contract 0.49.0, phase 22). By default the feature is off, as on a cluster that never switched it on: the overview and the settings answer,
// every other operation answers 409 backup_disabled, which is what the real operations answer while it is off. With the switch `?backup=on` (the tests call
// `setBackupOn`) the feature is on with one repository, a chain of backups, the archive of two groups, a restore point and a schedule, and the operations behave as the
// contract says: a schedule is checked (a faster expression than its kind allows is 422 schedule_interval_too_short), a task is a task, a repository starts `new`.

import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import type { TaskKind } from '@/api/types'
import {
  accepted,
  created,
  noContent,
  ok,
  paginate,
  problem,
  validationFailed,
  type Ctx,
  type Handler,
} from './http'
import { createTask } from './state'
import { drillOf } from './recovery'

type S = components['schemas']

const settings: S['BackupSettings'] = {
  archive: {
    compression: 'gzip',
    compressionLevel: 3,
    pushParallelism: 2,
    autoAbandonAtPercentOfWalDisk: 0,
    helperDeadlineSeconds: 120,
    timeoutSeconds: 300,
  },
  alerts: { noVerifiedBackupDays: 0, keySheetDays: 90 },
  backup: {
    fallbackToFull: true,
    switchWalSeconds: 30,
    endSegmentDeadlineSeconds: 900,
    source: 'standbyPreferred',
  },
}

interface BackupMockState {
  on: boolean
  repositories: S['BackupRepository'][]
  backups: S['Backup'][]
  schedules: S['BackupSchedule'][]
  points: S['RestorePoint'][]
  restores: S['Restore'][]
  /** The restores whose restored instance was promoted (a rollback is refused). */
  promoted: number[]
  runs: S['BackupRun'][]
  nextId: number
  /** Archiving waits for a restart of two instances (the card of the overview). */
  restart: boolean
  /** The servers whose WAL is on the shared WAL device: the switch-on needs a choice for each of them. */
  sharedWal: string[]
  /** The servers whose shared WAL device has not the room for the archive backlog: the switch-on answers 409 wal_device_too_small. */
  walTooSmall: string[]
  /** An unfinished upgrade of the cluster (phase 19) that a cluster restore ends: the plan names it and the confirmation must type its id. */
  upgrade: S['RestorePlan']['upgrade'] | null
  /** The retention policy of each repository that has one of its own (the two cluster settings are the defaults of the mock). */
  retention: Record<number, S['BackupRetentionRequest']>
  /** The overrides of the backup settings that each server has of its own (only the servers that have one). */
  serverSettings: Record<string, S['BackupServerSettings']['overrides']>
  /** The body of the last accepted switch-on, for the tests. */
  enableBody: S['BackupEnableRequest'] | null
  /** The key of each shared-key repository as its recovery sheet shows it (the id is the key); the mock keeps it to answer the check of the sheet. */
  sheets: Record<number, string>
  /** What every plan is refused for (a live transfer, for example); the tests set it. */
  planRefusals: S['RestorePlan']['refusals']
  /** The last body of setBackupRepositoryCredentials, for the tests (a real server keeps none). */
  lastCredentials: S['BackupCredentialsRequest'] | null
}

const T0 = '2026-12-01T10:00:00Z'

function fresh(on: boolean): BackupMockState {
  return {
    on,
    sharedWal: [],
    walTooSmall: [],
    upgrade: null,
    enableBody: null,
    sheets: {},
    retention: {},
    serverSettings: {},
    planRefusals: [],
    lastCredentials: null,
    repositories: on
      ? [
          {
            id: 1,
            name: 'main',
            kind: 'directory',
            directory: '/var/lib/kingres/repositories/main',
            encryption: 'none',
            state: 'ready',
            stateDetail: '',
            lastProbeAt: T0,
            warnings: [],
          },
        ]
      : [],
    backups: on
      ? [
          {
            id: 1,
            lineageId: 1,
            label: '20261201T020000Z-F',
            kind: 'full',
            parentLabel: null,
            state: 'verified',
            pgMajor: 18,
            sizeBytes: 5_000_000_000,
            storedBytes: 5_000_000_000,
            files: 1200,
          },
          {
            id: 2,
            lineageId: 1,
            label: '20261201T060000Z-I',
            kind: 'incremental',
            parentLabel: '20261201T020000Z-F',
            state: 'complete',
            pgMajor: 18,
            sizeBytes: 400_000_000,
            storedBytes: 400_000_000,
            files: 300,
          },
        ]
      : [],
    schedules: on
      ? [
          {
            id: 1,
            name: 'nightly',
            enabled: true,
            cron: '0 2 * * *',
            timezone: 'UTC',
            kind: 'incremental',
            repositoryId: null,
            options: {},
            nextRunAt: '2026-12-02T02:00:00Z',
            lastRunAt: T0,
            lastTaskId: 7,
            lastSkip: null,
            lastSkipAt: null,
          },
        ]
      : [],
    points: on
      ? [
          {
            id: 1,
            name: 'kingres-rp-c1-20261201T060000Z-1',
            takenAt: '2026-12-01T06:00:00Z',
            trigger: 'beforeRun',
            scheduleId: null,
            mapVersion: 7,
            nodes: [
              { nodeId: 1, groupId: 0, restoreLsn: '0/4000028', timeline: 1, walArrived: true },
              { nodeId: 2, groupId: 1, restoreLsn: '0/5000028', timeline: 1, walArrived: false },
            ],
            moves: [],
            prepared: { '1': 0, '2': 0 },
            state: 'taken',
            repositoryId: 1,
          },
        ]
      : [],
    restores: [],
    promoted: [],
    runs: on
      ? [
          {
            id: 1,
            taskId: 7,
            trigger: 'schedule',
            scheduleId: 1,
            kind: 'incremental',
            repositoryId: 1,
            restorePointId: 1,
            state: 'complete',
            startedAt: T0,
            finishedAt: T0,
            totals: null,
            controlFiles: null,
          },
        ]
      : [],
    nextId: 10,
    restart: false,
  }
}

let mock: BackupMockState = fresh(false)

/** Puts the mock back as it is on a cluster that never switched the feature on (the mock state is reset before each test case). */
export function resetBackupMock(): void {
  mock = fresh(false)
}

/** Switches the feature on or off in the mock, with its dataset. */
export function setBackupOn(on: boolean): void {
  mock = fresh(on)
}

/** Makes the overview say that archiving waits for a restart of two instances, one of them the primary of group 0. */
export function setBackupRestartPending(on: boolean): void {
  mock.restart = on
}

/** Says which servers have their WAL on the shared WAL device (the switch-on then needs a choice for each). */
export function setBackupSharedWal(servers: string[]): void {
  mock.sharedWal = servers
}

/** Says which of the servers on the shared WAL device have not the room for the archive backlog (the switch-on is then refused with the sizes). */
export function setBackupWalTooSmall(servers: string[]): void {
  mock.walTooSmall = servers
}

/** Says that an upgrade of the cluster is unfinished (or none): a cluster restore then names it and ends it. */
export function setBackupUpgrade(upgrade: S['RestorePlan']['upgrade'] | null): void {
  mock.upgrade = upgrade
}

/** The state of the mock, for the tests that look at what an operation changed. */
export function backupMockState(): BackupMockState {
  return mock
}

/** Wraps a handler so that it answers 409 backup_disabled while the feature is off. */
const needsOn =
  (h: Handler): Handler =>
  (ctx) => {
    if (!mock.on) throw problem('backup_disabled')
    return h(ctx)
  }

const DEFAULT_RETENTION: S['BackupRetentionRequest'] = {
  fullCount: 2,
  fullDays: 14,
  incrementalPerFull: 6,
  archiveDays: 0,
  keepRestorePoints: 0,
}

/** The four settings that one server may override, with their ranges. */
const SERVER_RANGES: Record<string, [number, number]> = {
  pushParallelism: [1, 8],
  rateLimitMegabytesPerSecond: [0, 10000],
  scratchMemoryMegabytes: [128, 65536],
  scratchReservePercent: [5, 50],
}

/** The server that a request names; one that is not in the mock cluster is not found. */
function serverOf(c: Ctx): string {
  const id = c.params.serverId ?? ''
  if (!c.s.servers.some((x) => x.id === id)) throw problem('not_found')
  return id
}

/** What the server answers for one server: its override and the values it runs with. */
function serverSettingsOf(id: string): S['BackupServerSettings'] {
  const own = mock.serverSettings[id] ?? {}
  const a = settings.archive
  const b = settings.backup
  const r = settings.restore
  const eff = {
    pushParallelism: own.pushParallelism ?? a?.pushParallelism ?? 2,
    rateLimitMegabytesPerSecond:
      own.rateLimitMegabytesPerSecond ?? b?.rateLimitMegabytesPerSecond ?? 50,
    scratchMemoryMegabytes: own.scratchMemoryMegabytes ?? r?.scratchMemoryMegabytes ?? 1024,
    scratchReservePercent: own.scratchReservePercent ?? r?.scratchReservePercent ?? 10,
  }
  return { serverId: id, overrides: { ...own }, effective: eff }
}

/** The policy of a repository as the server answers it: its own numbers, or the defaults, and the two settings beside them. */
function retentionOf(id: number): S['BackupRetention'] {
  const own = mock.retention[id]
  return {
    ...(own ?? DEFAULT_RETENTION),
    keepVerifiedDays: 30,
    abandonedBranchDays: 14,
    default: !own,
  }
}

const page = <T>(items: T[]) => ({ items, nextCursor: null })
const idOf = (c: Ctx, name: string): number => Number(c.params[name])

// A minimal reading of the cron expression: five fields, and the shortest interval of a kind.
function checkSchedule(body: S['BackupScheduleRequest']): void {
  const fields = body.cron.trim().split(/\s+/)
  if (fields.length !== 5)
    throw validationFailed([{ field: '/cron', message: 'five fields are needed' }])
  const minute = fields[0] ?? ''
  const every = /^\*\/(\d+)$/.exec(minute)
  const gap = minute === '*' ? 1 : every ? Number(every[1]) : 60
  const least = body.kind === 'restorePoint' ? 5 : 15
  if (fields.slice(1).every((f) => f === '*') && gap < least)
    throw problem(
      'schedule_interval_too_short',
      `A ${body.kind} schedule may not run more often than every ${least} minutes.`,
    )
}

function scheduleOf(id: number, body: S['BackupScheduleRequest']): S['BackupSchedule'] {
  return {
    id,
    name: body.name,
    enabled: body.enabled ?? true,
    cron: body.cron,
    timezone: body.timezone ?? 'UTC',
    kind: body.kind,
    repositoryId: body.repositoryId ?? null,
    options: body.options ?? {},
    nextRunAt: body.enabled === false ? null : '2026-12-02T02:00:00Z',
    lastRunAt: null,
    lastTaskId: null,
    lastSkip: null,
    lastSkipAt: null,
  }
}

// The plan of the mock: the chain of the first backups up to the restore point, with a digest that depends on the request, so that a changed request is a stale plan.
/** The time that the plan of an instance restore gives as the end of what survives; the person types it. */
export const INSTANCE_LAST_ARCHIVED = '2026-12-01T09:58:00Z'

function planOf(b: S['BackupRestoreRequest']): S['RestorePlan'] {
  if (b.kind === 'cluster' && b.target.type !== 'restorePoint')
    throw problem('target_not_allowed', 'A cluster is restored only to a restore point.')
  if (b.kind === 'instance' && b.target.type !== 'latest')
    throw problem('target_not_allowed', 'One instance is restored only to the end of its WAL.')
  if (
    b.target.type === 'restorePoint' &&
    !mock.points.some((p) => p.id === b.target.restorePointId)
  )
    throw problem('target_not_allowed', 'The restore point does not exist.')
  if ((b.kind === 'table' || b.kind === 'database') && b.newName === b.database)
    throw validationFailed([{ field: '/newName', message: 'A restore never overwrites.' }])
  const chain = mock.backups.slice(0, 2).map((x) => x.label)
  const point = mock.points.find((p) => p.id === b.target.restorePointId)
  return {
    digest: 'mock-' + JSON.stringify([b.kind, b.target, b.database, b.table, b.newName, b.groupId]),
    kind: b.kind,
    ...(b.kind === 'cluster' && point ? { restorePoint: point.name } : {}),
    target: b.target,
    request: b,
    groups: [
      {
        groupId: b.groupId ?? 0,
        systemIdentifier: '7714',
        backups: chain,
        walRange: { first: '000000010000000000000005', last: '000000010000000000000009', count: 5 },
        archiveComplete: true,
        bytes: 5_400_000_000,
        estimatedSeconds: 420,
        estimateInputs: {
          downloadMegabytesPerSecond: 50,
          downloadMeasured: true,
          replayMegabytesPerSecond: 20,
          walBytes: 83_886_080,
          chainBytes: 5_400_000_000,
        },
        target: { kind: 'name', value: 'kingres-rp-c1-20261201T060000Z-1', timeline: 1 },
        restoredBytes: 5_000_000_000,
        ...(b.kind === 'instance'
          ? {
              lastArchivedSegment: '000000010000000000000009',
              lastArchivedAt: INSTANCE_LAST_ARCHIVED,
              target: { kind: 'latest' as const, timeline: 1 },
            }
          : {}),
      },
    ],
    servers: [
      {
        serverId: '10.0.0.11',
        diskNeededBytes: 12_000_000_000,
        diskFreeBytes: 80_000_000_000,
        memoryMegabytes: 1024,
        terms: { D: 5_000_000_000, C: 5_400_000_000, W: 1_073_741_824, O: 0 },
      },
    ],
    loses: {
      hoursAfterPoint: 4,
      text: 'nothing: the object is restored under a new name and nothing that exists is changed',
    },
    rewinds: {
      ledgerChains: b.kind === 'cluster' ? ['shop: 1200 blocks published, 1180 restored'] : [],
    },
    reissues: { sequences: b.kind === 'cluster' },
    notRestored: ['owners and grants', 'functions, procedures and triggers', 'foreign keys'],
    notes: ['a table that was a ledger table is restored as an ordinary table: not a ledger'],
    ...(b.kind === 'cluster' && mock.upgrade ? { upgrade: mock.upgrade } : {}),
    confirmations:
      b.kind === 'instance'
        ? [
            'confirm: the word restore',
            'groupId',
            'lastArchivedTime',
            'planDigest',
            'acknowledgeDataLoss',
          ]
        : ['planDigest'],
    refusals: mock.planRefusals,
  }
}

function startTask(
  c: Ctx,
  kind: TaskKind,
  type: string,
  id: string,
  steps: string[],
  apply: () => void = () => undefined,
) {
  return accepted(
    createTask(c.s, { kind, subject: { type, id } as never, steps, cancellable: true, apply }),
  )
}

function restoreOf(c: Ctx): S['Restore'] {
  const r = mock.restores.find((x) => x.id === idOf(c, 'restoreId'))
  if (!r) throw problem('not_found')
  return r
}

export function backupHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    getBackupOverview: () =>
      ok(
        mock.on
          ? ({
              enabled: true,
              paused: false,
              repositories: mock.repositories.map((r) => ({
                id: r.id,
                name: r.name,
                state: r.state,
              })),
              archiving: mock.restart ? RESTART : ACTIVE,
              runReadiness: mock.restart
                ? {
                    ready: false,
                    reason: 'archiveWaitingForRestart',
                    detail: 'WAL archiving is waiting for a restart.',
                    instances: RESTART.restart.steps.filter((s) => s.archiveWaiting),
                  }
                : { ready: true, instances: [] },
            } satisfies S['BackupOverview'])
          : ({ enabled: false, paused: false } satisfies S['BackupOverview']),
      ),
    getBackupSettings: () => ok({ ...settings, servers: { ...mock.serverSettings } }),
    getServerBackupSettings: (c) => {
      const id = serverOf(c)
      return ok(serverSettingsOf(id))
    },
    setServerBackupSettings: (c) => {
      const id = serverOf(c)
      const b = c.body as Record<string, number | null>
      const next = { ...(mock.serverSettings[id] ?? {}) } as Record<string, number>
      const bad: { field: string; message: string }[] = []
      for (const [name, v] of Object.entries(b)) {
        const r = SERVER_RANGES[name]
        if (!r) {
          bad.push({ field: `/${name}`, message: 'This setting cannot be set for one server.' })
        } else if (v === null) {
          delete next[name]
        } else if (!Number.isInteger(v) || v < r[0] || v > r[1]) {
          bad.push({ field: `/${name}`, message: `Give a whole number from ${r[0]} to ${r[1]}.` })
        } else {
          next[name] = v
        }
      }
      if (bad.length > 0) throw validationFailed(bad)
      if (Object.keys(next).length === 0) delete mock.serverSettings[id]
      else mock.serverSettings[id] = next
      return ok(serverSettingsOf(id))
    },
    updateBackupSettings: () => ok(settings),
    // the repositories are made and read before the switch-on
    listBackupRepositories: () => ok(page(mock.repositories)),
    createBackupRepository: (c) => {
      const b = c.body as S['BackupRepositoryCreateRequest']
      if (mock.repositories.some((r) => r.name === b.name)) throw problem('already_exists')
      if (
        (b.directory ?? '').startsWith('/var/lib/kingres/instances') &&
        !b.acknowledgePlainDirectory
      )
        throw problem('repository_on_data_disk')
      const mode = b.encryption ?? 'none'
      if (b.kind === 's3') {
        const e = b.s3?.endpoint ?? ''
        if (!b.s3 || !/^https?:\/\//.test(e))
          throw validationFailed([{ field: '/s3/endpoint', message: 'Give an https URL.' }])
        if (e.startsWith('http://'))
          throw validationFailed([
            {
              field: '/s3/endpoint',
              message:
                'The endpoint is not https: the keys of a bucket are kept only for an https endpoint.',
            },
          ])
      }
      if (mode === 'public-key' && !(b.publicKey ?? '').startsWith('kingres-public-key-v1:'))
        throw validationFailed([
          {
            field: '/publicKey',
            message: 'The public key is not in the format of the key command.',
          },
        ])
      const id = mock.nextId++
      const r: S['BackupRepository'] = {
        id,
        name: b.name,
        kind: b.kind,
        ...(b.kind === 's3' ? { s3: b.s3 } : { directory: b.directory }),
        encryption: mode,
        state: 'new',
        stateDetail: '',
        lastProbeAt: null,
        warnings: [],
        keySheetCheckedAt: null,
        ...(b.kind === 's3' || mode !== 'none'
          ? {
              credentials: { generation: mode === 'none' ? 0 : 1, servers: [] },
              credentialsMissing: true,
            }
          : {}),
      }
      mock.repositories.push(r)
      let out: S['BackupRepositoryCreated'] = r
      if (mode === 'shared-key') {
        const key = `kingres-shared-key-v1:MOCKK-${String(id).padStart(5, '0')}-ABCDE-FGHIJ`
        mock.sheets[id] = key
        r.credentials = {
          generation: 1,
          servers: [{ serverId: '10.0.0.11', state: 'ok' }],
          changedBy: 'admin',
        }
        // the sheet is part of this answer only: the stored repository never holds it
        out = {
          ...r,
          recoverySheet: {
            key,
            clusterId: 'c-mock',
            repositoryId: id,
            repository: b.name,
            mode: 'shared-key',
          },
        }
      }
      return created(out)
    },
    setBackupRepositoryCredentials: (c) => {
      const r = mock.repositories.find((x) => x.id === idOf(c, 'repositoryId'))
      if (!r) throw problem('not_found')
      const b = c.body as S['BackupCredentialsRequest']
      if (r.kind !== 's3')
        throw validationFailed([
          { field: '/repositoryId', message: 'Only a repository of the kind s3 has access keys.' },
        ])
      if (!b.accessKeyId || !b.secretAccessKey)
        throw validationFailed([
          { field: '/secretAccessKey', message: 'The access key id and the secret are required.' },
        ])
      mock.lastCredentials = b
      return startTask(
        c,
        'backup.repository.credentials',
        'repository-credentials',
        String(r.id),
        ['Send the credentials to every server'],
        () => {
          const generation = (r.credentials?.generation ?? 0) + 1
          r.credentials = {
            generation,
            changedBy: 'admin',
            changedAt: T0,
            servers: [
              { serverId: '10.0.0.11', state: 'ok' },
              { serverId: '10.0.0.12', state: 'ok' },
            ],
          }
          r.credentialsMissing = false
        },
      )
    },
    checkBackupKey: (c) => {
      const r = mock.repositories.find((x) => x.id === idOf(c, 'repositoryId'))
      if (!r) throw problem('not_found')
      if (r.encryption === 'none')
        throw validationFailed([
          { field: '/repositoryId', message: 'The repository is not encrypted: it has no key.' },
        ])
      const key = (c.body as { key: string }).key
      if (!key.startsWith('kingres-'))
        throw validationFailed([{ field: '/key', message: 'The text is not a key.' }])
      if (mock.sheets[r.id] !== key.trim()) throw problem('key_check_failed')
      r.keySheetCheckedAt = T0
      return ok({ ok: true, opened: ['canary'], keySheetCheckedAt: T0 })
    },
    getBackupRepository: (c) => {
      const r = mock.repositories.find((x) => x.id === idOf(c, 'repositoryId'))
      if (!r) throw problem('not_found')
      return ok(r)
    },
    enableBackup: (c) => {
      const b = c.body as S['BackupEnableRequest']
      if (b.acknowledgeReload !== true)
        throw validationFailed([
          { field: '/acknowledgeReload', message: 'acknowledgeReload must be true.' },
        ])
      const rp = b.restorePointSchedule
      if (!rp || (rp.mode !== 'aroundBackupsOnly' && rp.mode !== 'interval'))
        throw validationFailed([
          {
            field: '/restorePointSchedule/mode',
            message: 'Choose the restore points the site wants.',
          },
        ])
      if (
        rp.mode === 'interval' &&
        ![5, 6, 10, 12, 15, 20, 30, 60, 120, 180, 240, 360, 480, 720, 1440].includes(
          rp.everyMinutes ?? 0,
        )
      )
        throw validationFailed([
          {
            field: '/restorePointSchedule/everyMinutes',
            message: 'That interval cannot be scheduled.',
          },
        ])
      const repo = b.repositoryId
        ? mock.repositories.find((x) => x.id === b.repositoryId)
        : mock.repositories.length === 1
          ? mock.repositories[0]
          : undefined
      if (!repo) {
        if (b.repositoryId) throw problem('not_found')
        throw validationFailed([{ field: '/repositoryId', message: 'Name the repository.' }])
      }
      if (repo.encryption && repo.encryption !== 'none' && !repo.keySheetCheckedAt)
        throw problem(
          'key_sheet_unchecked',
          `The recovery sheet of the repository ${repo.name} was never checked.`,
        )
      const small = mock.sharedWal.filter((s) => mock.walTooSmall.includes(s))
      if (small.length > 0)
        throw problem(
          'wal_device_too_small',
          `${small[0]}: the WAL device /dev/sdb1 xfs has 6442450944 bytes free and the instances need 7516192768 for their WAL (1073741824 of them for the archive backlog: 64 segments for each of 1 instances).`,
        )
      const missing = mock.sharedWal.filter(
        (s) => !(b.walDevicePolicy ?? []).some((p) => p.serverId === s),
      )
      if (missing.length > 0)
        throw problem(
          'wal_device_choice_required',
          `The WAL of ${missing.join(', ')} is on the shared WAL device.`,
        )
      mock.enableBody = b
      return startTask(
        c,
        'backup.enable',
        'cluster',
        'backup-enable',
        [
          'Check every server and the repository',
          'Switch the feature on in the catalogue',
          'Stage the archive on every server',
          'Offer the restart that archiving needs',
        ],
        () => {
          repo.state = 'ready'
          repo.lastProbeAt = T0
          mock.on = true
          mock.restart = true
          if (rp.mode === 'interval')
            mock.schedules.push(
              scheduleOf(mock.nextId++, {
                name: 'restore points (from the switch-on)',
                kind: 'restorePoint',
                cron:
                  rp.everyMinutes && rp.everyMinutes < 60
                    ? `*/${rp.everyMinutes} * * * *`
                    : `0 */${(rp.everyMinutes ?? 60) / 60} * * *`,
              }),
            )
        },
      )
    },
    disableBackup: needsOn((c) => {
      const b = c.body as S['BackupDisableRequest']
      if (b.confirm !== 'disable' || b.acknowledgeChainBreak !== true)
        throw validationFailed([
          { field: '/confirm', message: 'Type disable and confirm the break of the chain.' },
        ])
      return startTask(
        c,
        'backup.disable',
        'cluster',
        'backup-enable',
        [
          'Cancel the backup tasks that run',
          'Switch the archive off on every server',
          'Record the switch-off',
        ],
        () => {
          mock.on = false
          mock.restart = false
        },
      )
    }),
    // works while the feature is off, as reading a repository does; a schedule that names it keeps it
    deleteBackupRepository: (c) => {
      const id = idOf(c, 'repositoryId')
      const i = mock.repositories.findIndex((x) => x.id === id)
      if (i < 0) throw problem('not_found')
      const named = mock.schedules.filter((x) => x.repositoryId === id)
      if (named.length > 0) {
        throw problem(
          'repository_in_use',
          `The repository is still in use: ${named.length} schedule(s) name it (${named.map((x) => x.name).join(', ')}): delete them or give them another repository.`,
        )
      }
      mock.repositories.splice(i, 1)
      return noContent()
    },
    probeBackupRepository: needsOn((c) => {
      const r = mock.repositories.find((x) => x.id === idOf(c, 'repositoryId'))
      if (!r) throw problem('not_found')
      return startTask(
        c,
        'backup.repository.probe',
        'repository-probe',
        String(r.id),
        ['Probe the repository on every server and record the result'],
        () => {
          r.state = 'ready'
          r.lastProbeAt = T0
        },
      )
    }),
    getBackupRetention: needsOn((c) => {
      const id = idOf(c, 'repositoryId')
      if (!mock.repositories.some((x) => x.id === id)) throw problem('not_found')
      return ok(retentionOf(id))
    }),
    setBackupRetention: needsOn((c) => {
      const id = idOf(c, 'repositoryId')
      if (!mock.repositories.some((x) => x.id === id)) throw problem('not_found')
      const b = c.body as S['BackupRetentionRequest']
      const bad: { field: string; message: string }[] = []
      const range = (field: keyof S['BackupRetentionRequest'], lo: number, hi: number): void => {
        const v = b[field]
        if (!Number.isInteger(v) || v < lo || v > hi)
          bad.push({ field: `/${field}`, message: `Give a whole number from ${lo} to ${hi}.` })
      }
      range('fullCount', 1, 1000)
      range('fullDays', 1, 3650)
      range('incrementalPerFull', 0, 1000)
      range('archiveDays', 0, 3650)
      range('keepRestorePoints', 0, 100000)
      if (bad.length > 0) throw validationFailed(bad)
      mock.retention[id] = { ...b }
      return ok(retentionOf(id))
    }),
    expireBackups: needsOn((c) => {
      const r = mock.repositories.find((x) => x.id === idOf(c, 'repositoryId'))
      if (!r) throw problem('not_found')
      if (c.url.searchParams.get('dryRun') === 'true')
        return ok({
          kept: ['20261201T020000Z-F', '20261201T060000Z-I'],
          expired: [],
          reasons: { '20261201T020000Z-F': 'the newest chain' },
          walFilesDeleted: 0,
        } satisfies S['BackupExpirePlan'])
      return startTask(c, 'backup.expire', 'repository', String(r.id), [
        'Apply the retention policy',
      ])
    }),
    getBackupArchive: needsOn(() =>
      ok({
        lineages: [
          {
            lineageId: 1,
            groupId: 0,
            hasGap: false,
            lastArchived: '000000010000000000000009',
            timelines: [
              {
                timeline: 1,
                first: '000000010000000000000001',
                last: '000000010000000000000009',
                count: 9,
              },
            ],
          },
          {
            lineageId: 2,
            groupId: 1,
            hasGap: true,
            lastArchived: '000000010000000000000004',
            timelines: [
              {
                timeline: 1,
                first: '000000010000000000000001',
                last: '000000010000000000000004',
                count: 3,
                gaps: ['000000010000000000000002'],
              },
            ],
          },
        ],
      } satisfies S['BackupArchiveState']),
    ),
    // one lineage per lineage id of the backups: repository 1, the group of the id, an identifier of its own
    listBackupLineages: needsOn((c) =>
      ok(
        paginate(
          [...new Set(mock.backups.map((x) => x.lineageId))].map((id) => ({
            id,
            repositoryId: 1,
            groupId: id - 1,
            systemIdentifier: `74400000000000000${id}`,
            state: 'archiving' as const,
          })),
          c.url,
        ),
      ),
    ),
    listBackups: needsOn(() => ok(page(mock.backups))),
    getBackup: needsOn((c) => {
      const b = mock.backups.find((x) => x.id === idOf(c, 'backupId'))
      if (!b) throw problem('not_found')
      return ok(b)
    }),
    startBackupRun: needsOn((c) => {
      if (mock.restart) throw problem('backup_archive_waiting')
      return startTask(c, 'backup.run', 'cluster', 'backup', [
        'Record the run',
        'Back up group 0',
        'Finish the run',
      ])
    }),
    verifyBackup: needsOn((c) => {
      const b = mock.backups.find((x) => x.id === idOf(c, 'backupId'))
      if (!b) throw problem('not_found')
      if (b.state === 'running' || b.state === 'failed' || b.state === 'expired')
        throw validationFailed([{ field: '/backupId', message: 'That backup cannot be verified.' }])
      return startTask(c, 'backup.verify', 'backup', String(b.id), ['Verify the backup'], () => {
        b.state = 'verified'
      })
    }),
    listBackupSchedules: needsOn(() => ok(page(mock.schedules))),
    getBackupSchedule: needsOn((c) => {
      const s = mock.schedules.find((x) => x.id === idOf(c, 'scheduleId'))
      if (!s) throw problem('not_found')
      return ok(s)
    }),
    createBackupSchedule: needsOn((c) => {
      const b = c.body as S['BackupScheduleRequest']
      checkSchedule(b)
      if (mock.schedules.some((s) => s.name === b.name)) throw problem('already_exists')
      const s = scheduleOf(mock.nextId++, b)
      mock.schedules.push(s)
      return created(s)
    }),
    updateBackupSchedule: needsOn((c) => {
      const i = mock.schedules.findIndex((x) => x.id === idOf(c, 'scheduleId'))
      const old = mock.schedules[i]
      if (!old) throw problem('not_found')
      const b = c.body as S['BackupScheduleRequest']
      checkSchedule(b)
      const s = scheduleOf(old.id, b)
      mock.schedules[i] = s
      return ok(s)
    }),
    deleteBackupSchedule: needsOn((c) => {
      const i = mock.schedules.findIndex((x) => x.id === idOf(c, 'scheduleId'))
      if (i < 0) throw problem('not_found')
      mock.schedules.splice(i, 1)
      return noContent()
    }),
    listBackupRuns: needsOn(() => ok(page(mock.runs))),
    getBackupRun: needsOn((c) => {
      const r = mock.runs.find((x) => x.id === idOf(c, 'runId'))
      if (!r) throw problem('not_found')
      return ok(r)
    }),
    listRestorePoints: needsOn(() => ok(page(mock.points))),
    getRestorePoint: needsOn((c) => {
      const p = mock.points.find((x) => x.id === idOf(c, 'restorePointId'))
      if (!p) throw problem('not_found')
      return ok(p)
    }),
    createRestorePoint: needsOn((c) =>
      startTask(c, 'backup.restorepoint', 'cluster', 'backup-restorepoint', [
        'Take the restore point',
      ]),
    ),
    planRestore: needsOn((c) => {
      const b = c.body as S['BackupRestoreRequest']
      return ok(planOf(b))
    }),
    startRestore: needsOn((c) => {
      const b = c.body as S['BackupRestoreStartRequest']
      if (b.kind === 'instance' && b.groupId === 0)
        throw problem(
          'target_not_allowed',
          'The restore of the map group is part of the restore of a cluster.',
        )
      const plan = planOf(b)
      if (b.planDigest !== plan.digest) throw problem('plan_stale')
      if (mock.restores.some((r) => r.state === 'planned' || r.state === 'running'))
        throw problem('restore_in_progress')
      if (b.kind === 'cluster') {
        if (
          b.confirm?.word !== 'restore' ||
          b.confirm.restorePoint !== plan.restorePoint ||
          b.confirm.clusterName !== c.s.clusterName
        )
          throw validationFailed([
            {
              field: '/confirm',
              message:
                'Type the word restore, the name of the cluster and the name of the restore point.',
            },
          ])
        if (plan.upgrade && b.confirm.upgrade !== plan.upgrade.name)
          throw validationFailed([
            {
              field: '/confirm/upgrade',
              message: `An upgrade of the cluster is unfinished and the restore ends it: type its id, ${plan.upgrade.name}.`,
            },
          ])
        if (mock.planRefusals.some((r) => r.code === 'transfer_active') && !b.endTransfers)
          throw validationFailed([
            { field: '/endTransfers', message: 'A live transfer is active: say that it is ended.' },
          ])
        for (const k of [
          'acknowledgeDataLoss',
          'acknowledgeDowntime',
          'acknowledgeLedger',
          'acknowledgeSequences',
          'acknowledgeStandbys',
        ] as const)
          if (!b[k]) throw validationFailed([{ field: '/' + k, message: 'Acknowledge it.' }])
      }
      if (b.kind === 'instance') {
        const cf = b.confirm
        if (cf?.word !== 'restore')
          throw validationFailed([{ field: '/confirm/word', message: 'Type the word restore.' }])
        if (cf.groupId !== b.groupId)
          throw validationFailed([
            { field: '/confirm/groupId', message: 'Type the number of the group.' },
          ])
        if (cf.lastArchivedTime !== INSTANCE_LAST_ARCHIVED)
          throw validationFailed([
            {
              field: '/confirm/lastArchivedTime',
              message: 'Type the time that the plan gives: ' + INSTANCE_LAST_ARCHIVED,
            },
          ])
        if (!b.acknowledgeDataLoss)
          throw validationFailed([
            { field: '/acknowledgeDataLoss', message: 'Acknowledge the loss of data.' },
          ])
      }
      const restore: S['Restore'] = {
        id: mock.nextId++,
        taskId: null,
        kind: b.kind,
        target: b as unknown as Record<string, unknown>,
        plan: plan as unknown as Record<string, unknown>,
        state: 'planned',
        startedAt: null,
        finishedAt: null,
        report: null,
        createdAt: T0,
        requestedBy: 'admin',
      }
      mock.restores.unshift(restore)
      return startTask(
        c,
        b.kind === 'table'
          ? 'backup.restore.table'
          : b.kind === 'instance'
            ? 'backup.restore.instance'
            : b.kind === 'cluster'
              ? 'backup.restore.cluster'
              : 'backup.restore.database',
        'cluster',
        'backup-restore',
        b.kind === 'instance'
          ? [
              'Check the plan and put the marker on every server',
              'Stop the instances of the group (point of no return)',
              'Restore the chain beside the old data directory',
              'Promote the restored instance',
              'End the marker, start the first backup and record the report',
            ]
          : [
              'Restore the object from the backup into a scratch place and load it under the new name',
            ],
        () => {
          restore.state = 'completed'
          restore.finishedAt = T0
          restore.report =
            b.kind === 'instance'
              ? {
                  restoredAt: T0,
                  group: b.groupId,
                  newTimeline: 2,
                  oldDirectories: [{ serverId: '10.0.0.11', bytes: 5_000_000_000 }],
                }
              : {
                  restoredAt: T0,
                  report: { tables: [{ rows: 1200 }], notRestored: plan.notRestored ?? [] },
                }
        },
      )
    }),
    resumeRestore: needsOn((c) => {
      const r = restoreOf(c)
      if (r.state !== 'running') throw problem('restore_in_progress', 'The restore is not paused.')
      return startTask(c, 'backup.restore.instance', 'cluster', 'backup-restore', ['Resume'])
    }),
    rollbackRestore: needsOn((c) => {
      const r = restoreOf(c)
      if (r.state !== 'running') throw problem('restore_in_progress', 'The restore is not paused.')
      if (mock.promoted.includes(r.id)) throw problem('restore_promoted')
      return startTask(
        c,
        'backup.restore.rollback',
        'cluster',
        'backup-restore',
        ['Put the old data directories back and start the old instances'],
        () => {
          r.state = 'rolledBack'
          r.finishedAt = T0
        },
      )
    }),
    takeOverRestore: needsOn((c) => {
      const r = restoreOf(c)
      if (r.state !== 'running') throw problem('restore_in_progress', 'The restore is not paused.')
      // the contract: only a paused restore can be taken over (its task is paused; the restore itself stays running)
      const rec = r.taskId == null ? undefined : c.s.tasks.find((x) => x.task.id === r.taskId)
      if (rec && rec.task.state !== 'paused')
        throw problem('restore_in_progress', 'The restore is not paused.')
      return startTask(c, 'backup.restore.instance', 'cluster', 'backup-restore', ['Continue'])
    }),
    cleanupRestore: needsOn((c) => {
      const r = restoreOf(c)
      if (r.state !== 'completed')
        throw problem('restore_in_progress', 'The restore is not finished.')
      return startTask(
        c,
        'backup.restore.cleanup',
        'cluster',
        'backup-restore',
        ['Remove the old data directories'],
        () => {
          r.report = { ...(r.report ?? {}), oldDirectories: [] }
        },
      )
    }),
    listRestores: needsOn(() => ok(page(mock.restores))),
    getRestore: needsOn((c) => {
      const r = mock.restores.find((x) => x.id === idOf(c, 'restoreId'))
      if (!r) throw problem('not_found')
      return ok(r)
    }),
    getRestoreDrill: needsOn((c) => ok(drillOf(restoreOf(c)))),
    listRestoreDrills: needsOn(() => ok(page(mock.restores.map(drillOf)))),
    rebuildBackupCatalog: needsOn((c) =>
      startTask(c, 'backup.catalog.rebuild', 'cluster', 'backup-catalog', [
        'Fill the catalogue again from the repository',
      ]),
    ),
  }
}

const ACTIVE: S['BackupArchiving'] = {
  state: 'active',
  restart: { needed: false, serverIds: [], steps: [], downtimeGroups: [], staged: [] },
}
const RESTART: S['BackupArchiving'] = {
  state: 'waitingForRestart',
  restart: {
    needed: true,
    serverIds: ['10.0.0.11'],
    steps: [
      {
        serverId: '10.0.0.11',
        instanceId: 2,
        group: 1,
        role: 'standby',
        archiveWaiting: true,
        downtime: false,
      },
      {
        serverId: '10.0.0.11',
        instanceId: 1,
        group: 0,
        role: 'primary',
        archiveWaiting: true,
        downtime: true,
      },
    ],
    downtimeGroups: [0],
    staged: [
      { serverId: '10.0.0.11', instanceId: 1, name: 'archive_mode' },
      { serverId: '10.0.0.11', instanceId: 1, name: 'shared_buffers' },
    ],
  },
}
