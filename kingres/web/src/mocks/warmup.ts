// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The 31 operations of the tag `Warm-up` (contract 0.40.0, a placeholder number, phase 20) for the mock API. Everything is off in a new
// cluster, as the design says (rule 1): the mock answers 409 `warmup_disabled` for an operation whose part is off, and works with the
// settings, the policies and the runs that it keeps. The reports, the advice and the WAL answer small, honest figures: the mock has no real
// memory to read, so a figure that cannot be known is `null`, never zero.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, noContent, ok, problem, validationFailed, type Ctx, type Handler } from './http'
import { createTask, type MockState } from './state'
import { setupFigures } from './memory'

type S = components['schemas']
type Settings = S['WarmupSettings']
type Part = 'manual' | 'autoPrewarm' | 'keeper' | 'advice' | 'profiles' | 'walMove'

export interface WarmupState {
  settings: Settings
  databases: S['WarmupDatabase'][]
  policies: S['WarmPolicy'][]
  runs: S['WarmupRun'][]
  nextPolicyId: number
  nextRunId: number
  overrides: S['ServerWarmupSettings'][]
  /** The load of the automatic prewarm that runs now, as `serverId/instanceId`, with the database it loads (the mock has the library in every list). */
  loading: Record<string, string>
  /** A device is mounted at the WAL root (the mock answers the read of the WAL directory with it). */
  walMounted?: boolean
  /** The time of the host report, set by the first refresh (null: none was read yet). */
  hostReadAt?: string
}

/** The host report of the mock: the first server has huge pages reserved short of the need, the others have none reserved. */
function hostServers(s: MockState): S['HostReport']['servers'] {
  return s.servers.map((sv, i) => ({
    serverId: sv.id,
    reachable: true,
    hugePages: {
      hugePagesSetting: 'try',
      status: i === 0 ? 'off' : 'unknown',
      instances: [{ instanceId: 1, neededPages: 1030, plannedPages: null, plannedSource: 'none' }],
      host: {
        pageSizeKiB: 2048,
        total: i === 0 ? 512 : 0,
        free: i === 0 ? 512 : 0,
        reserved: 0,
        surplus: 0,
      },
      thp: { enabled: 'madvise', defrag: 'madvise' },
      swappiness: 60,
      overcommitMemory: 0,
      overcommitRatio: 50,
      recommendations: [
        {
          key: 'vm.nr_hugepages',
          current: i === 0 ? '512' : '0',
          recommended: '1031',
          text: 'The instances of this server need 1031 huge pages (the pages of each instance plus one as slack).',
        },
        {
          key: 'vm.swappiness',
          current: '60',
          recommended: '10',
          text: 'A low value keeps the buffers of the database in memory; provisional until the measurements of the phase.',
        },
      ],
      script: { present: true },
    },
  }))
}

function defaults(): Settings {
  return {
    enabled: false,
    generation: 0,
    pausedUntil: null,
    manual: { enabled: false },
    autoPrewarm: { enabled: false, stopWaitSeconds: 10 },
    keeper: {
      enabled: false,
      intervalSeconds: 300,
      probeSeconds: 30,
      maxPassMinutes: 60,
      afterStartDelaySeconds: 60,
      bufferReadIntervalSeconds: 300,
      bufferReadSecondsPerGiB: 60,
      bufferReadTimeoutSeconds: 60,
      lossCheckSeconds: 300,
      lossTriggerPercent: 5,
      maxRewarmMegabytesPerHour: 4096,
      warmSyncApplyStandbys: false,
      events: { start: true, promotion: true, moveEnd: true, newPartition: true },
      warmStandbys: true,
      hysteresisPercent: 5,
      maxFailureBackoffMinutes: 360,
    },
    advice: { enabled: false },
    profiles: { enabled: false },
    walMove: { enabled: false, stopWaitMinutes: 30, orphanMinutes: 10 },
    limits: {
      readLimitMegabytesPerSecond: 64,
      chunkBlocks: 1024,
      chunkTargetMillis: 100,
      chunkStatementTimeoutMs: 1000,
      lockTimeoutMs: 100,
      sliceMillis: 1000,
      maxStandbyLagBytes: null,
      maxReplayDelayMillis: 200,
      maxRelationsPerPolicy: 20000,
      hours: [],
      maxWaitMinutes: 30,
      maxPauseMinutes: 240,
    },
    budget: {
      budgetPercent: 50,
      serverMemoryCeilingPercent: 50,
      osReservePercent: 10,
      backendWorkMemFactor: 2,
      backendBaseMegabytes: 8,
    },
    alerts: { belowTargetMinutes: 15 },
    runRetentionDays: 14,
    servers: [],
    warnings: [],
  }
}

export function createWarmupState(): WarmupState {
  return {
    settings: defaults(),
    databases: [],
    policies: [],
    runs: [],
    nextPolicyId: 1,
    nextRunId: 1,
    overrides: [],
    // The first server loads its list after a start, so that the page has a load to show and to stop.
    loading: { '10.0.0.11/1': 'shop' },
  }
}

export function warmupOf(s: MockState): WarmupState {
  s.warmup ??= createWarmupState()
  return s.warmup
}

/** The switch of a part and of the master switch: a part works only when both are on. */
function partOn(w: WarmupState, part: Part | null): boolean {
  if (!w.settings.enabled) return false
  return part === null ? true : w.settings[part].enabled
}

export function need(s: MockState, part: Part | null): WarmupState {
  const w = warmupOf(s)
  if (!partOn(w, part)) {
    throw problem(
      'warmup_disabled',
      !w.settings.enabled
        ? 'Warm-up is switched off (the master switch "enabled").'
        : `The part "${part}" of Warm-up is switched off.`,
    )
  }
  return w
}

function merge(base: Record<string, unknown>, patch: Record<string, unknown>): void {
  for (const [k, v] of Object.entries(patch)) {
    const b = base[k]
    if (
      v &&
      typeof v === 'object' &&
      !Array.isArray(v) &&
      b &&
      typeof b === 'object' &&
      !Array.isArray(b)
    )
      merge(b as Record<string, unknown>, v as Record<string, unknown>)
    else base[k] = v
  }
}

const view = (w: WarmupState): Settings => ({ ...w.settings, servers: w.overrides })

function overview(w: WarmupState): S['WarmupOverview'] {
  const on = (p: Part): boolean => partOn(w, p)
  return {
    enabled: w.settings.enabled,
    generation: w.settings.generation,
    parts: {
      manual: on('manual'),
      autoPrewarm: on('autoPrewarm'),
      keeper: on('keeper'),
      advice: on('advice'),
      profiles: on('profiles'),
      walMove: on('walMove'),
    },
    pausedUntil: w.settings.pausedUntil,
    unfinished: { walMoves: [], memoryApplies: [], stagedMemory: [] },
    pausedRuns: [],
  }
}

function updateSettings(c: Ctx): ReturnType<Handler> {
  const w = warmupOf(c.s)
  const b = (c.body ?? {}) as Record<string, unknown>
  if (Object.keys(b).length === 0)
    throw validationFailed([
      { field: '/', message: 'at least one property is required', code: 'required' },
    ])
  for (const k of ['pausedUntil', 'servers', 'warnings'])
    if (k in b)
      throw validationFailed([{ field: `/${k}`, message: 'is read-only', code: 'read_only' }])
  if ('generation' in b) {
    if (b.generation !== w.settings.generation)
      throw problem('revision_conflict', 'The settings were changed; read them again.')
    delete b.generation
  }
  const next = structuredClone(w.settings) as unknown as Record<string, unknown>
  merge(next, b)
  const limits = (next.limits ?? {}) as {
    chunkTargetMillis: number
    chunkStatementTimeoutMs: number
  }
  if (limits.chunkStatementTimeoutMs < limits.chunkTargetMillis)
    throw problem(
      'warmup_setting_conflict',
      'limits.chunkStatementTimeoutMs must not be below limits.chunkTargetMillis.',
    )
  w.settings = { ...(next as unknown as Settings), generation: w.settings.generation + 1 }
  return ok(view(w))
}

const instanceStates = (): S['WarmInstanceState'][] => []

function policyKey(c: Ctx): string {
  return `${c.params.databaseName}/${c.params.schemaName}.${c.params.tableName}`
}

function findPolicy(w: WarmupState, c: Ctx): S['WarmPolicy'] | undefined {
  return w.policies.find(
    (p) =>
      p.database === c.params.databaseName &&
      p.schema === c.params.schemaName &&
      p.table === c.params.tableName,
  )
}

function putPolicy(c: Ctx): ReturnType<Handler> {
  const w = need(c.s, 'keeper')
  const db = w.databases.find((d) => d.database === c.params.databaseName)
  if (!db || !db.enabled) throw problem('warmup_database_off', 'Warm-up is off for the database.')
  const b = (c.body ?? {}) as S['WarmPolicyRequest']
  const cur = findPolicy(w, c)
  if (cur && b.revision !== undefined && b.revision !== cur.revision)
    throw problem('revision_conflict', 'The policy was changed; read it again.')
  const options: S['WarmPolicyOptions'] = {
    enabled: true,
    indexes: true,
    toast: false,
    newestPartitions: null,
    priority: 100,
    targetPercent: 95,
    standbys: null,
    ...(cur?.options ?? {}),
    ...(b.options ?? {}),
  }
  const now = new Date().toISOString()
  const user = c.s.session?.username ?? 'system'
  const p: S['WarmPolicy'] = {
    id: cur?.id ?? w.nextPolicyId++,
    database: c.params.databaseName ?? '',
    schema: c.params.schemaName ?? '',
    table: c.params.tableName ?? '',
    options,
    binding: {
      state: 'ok',
      boundOid: 16384,
      boundSignature: 'mock',
      nowOid: null,
      nowSignature: null,
      sameColumns: null,
      checkedAt: null,
    },
    state: options.enabled ? 'unknown' : 'off',
    instances: instanceStates(),
    revision: (cur?.revision ?? 0) + 1,
    createdAt: cur?.createdAt ?? now,
    createdBy: cur?.createdBy ?? user,
    updatedAt: now,
    updatedBy: user,
  }
  w.policies = [...w.policies.filter((x) => x.id !== p.id), p].sort((a, b2) => a.id - b2.id)
  return ok(p)
}

function startTask(
  c: Ctx,
  kind: 'memory.run' | 'memory.apply' | 'warmup.install' | 'wal.move',
  subject: { type: string; id: string },
  steps: string[],
) {
  return accepted(
    createTask(c.s, {
      kind,
      subject: subject as never,
      steps,
      cancellable: true,
      apply: () => undefined,
    }),
  )
}

function runOf(c: Ctx): S['WarmupRun'] {
  const w = warmupOf(c.s)
  const r = w.runs.find((x) => String(x.id) === c.params.runId)
  if (!r) throw problem('not_found', 'No such run.')
  return r
}

export function warmupHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    getWarmup: (c) => ok(overview(warmupOf(c.s))),
    getWarmupSettings: (c) => ok(view(warmupOf(c.s))),
    updateWarmupSettings: updateSettings,
    pauseAllWarming: (c) => {
      const w = need(c.s, null)
      const minutes = ((c.body ?? {}) as { minutes?: number }).minutes
      if (minutes === undefined || minutes < 0 || minutes > w.settings.limits.maxPauseMinutes)
        throw validationFailed([
          { field: '/minutes', message: 'out of range', code: 'out_of_range' },
        ])
      w.settings = {
        ...w.settings,
        generation: w.settings.generation + 1,
        pausedUntil: minutes === 0 ? null : new Date(Date.now() + minutes * 60_000).toISOString(),
      }
      return ok(overview(w))
    },
    setServerWarmupSettings: (c) => {
      const w = need(c.s, null)
      const id = c.params.serverId ?? ''
      if (!c.s.servers.some((x) => x.id === id)) throw problem('not_found', 'No such server.')
      const b = (c.body ?? {}) as Partial<S['ServerWarmupSettings']>
      const rec: S['ServerWarmupSettings'] = {
        serverId: id,
        budgetPercent: b.budgetPercent ?? null,
        readLimitMegabytesPerSecond: b.readLimitMegabytesPerSecond ?? null,
        memoryCeilingPercent: b.memoryCeilingPercent ?? null,
        updatedAt: new Date().toISOString(),
        updatedBy: c.s.session?.username ?? 'system',
      }
      w.overrides = w.overrides.filter((x) => x.serverId !== id)
      if (
        rec.budgetPercent !== null ||
        rec.readLimitMegabytesPerSecond !== null ||
        rec.memoryCeilingPercent !== null
      )
        w.overrides.push(rec)
      return ok(rec)
    },
    getWarmupReport: (c) => {
      need(c.s, 'manual')
      return ok({
        generatedAt: new Date().toISOString(),
        exact: false,
        servers: [],
        warmSet: { bytes: null, fits: null },
      })
    },
    refreshWarmupReport: (c) => {
      need(c.s, 'manual')
      return ok({
        generatedAt: new Date().toISOString(),
        exact: false,
        servers: [],
        warmSet: { bytes: null, fits: null },
      })
    },
    listWarmupDatabases: (c) => {
      const w = need(c.s, null)
      return ok({ items: w.databases, nextCursor: null })
    },
    setWarmupDatabase: (c) => {
      const w = warmupOf(c.s)
      const name = c.params.databaseName ?? ''
      if (!c.s.databases.some((d) => d.info.name === name))
        throw problem('not_found', 'No such database.')
      const enabled = ((c.body ?? {}) as { enabled?: boolean; revokePublic?: boolean }).enabled
      if (enabled === undefined)
        throw validationFailed([{ field: '/enabled', message: 'is required', code: 'required' }])
      const now = new Date().toISOString()
      const rec: S['WarmupDatabase'] = {
        database: name,
        enabled,
        state: enabled ? 'on' : 'off',
        reason: null,
        installed: [],
        changedAt: now,
        changedBy: c.s.session?.username ?? 'system',
        taskId: null,
      }
      if (!enabled) {
        w.databases = [...w.databases.filter((d) => d.database !== name), rec]
        return ok(rec)
      }
      need(c.s, 'manual')
      w.databases = [...w.databases.filter((d) => d.database !== name), rec]
      return startTask(c, 'warmup.install', { type: 'warmup', id: `database:${name}` }, [
        'Check the nodes',
        'Install the extensions',
        'Switch the database on',
      ])
    },
    listWarmTables: (c) => {
      const w = need(c.s, 'keeper')
      return ok({ items: w.policies, nextCursor: null })
    },
    getWarmPolicy: (c) => {
      const w = need(c.s, 'keeper')
      const p = findPolicy(w, c)
      if (!p) throw problem('not_found', `The table ${policyKey(c)} has no warm policy.`)
      return ok(p)
    },
    putWarmPolicy: putPolicy,
    deleteWarmPolicy: (c) => {
      const w = need(c.s, 'keeper')
      const p = findPolicy(w, c)
      if (!p) throw problem('not_found', 'The table has no warm policy.')
      w.policies = w.policies.filter((x) => x.id !== p.id)
      return noContent()
    },
    previewWarmPolicy: (c) => {
      need(c.s, 'keeper')
      return ok({ fits: true, instances: [] })
    },
    adoptWarmPolicy: (c) => {
      const w = need(c.s, 'keeper')
      const p = findPolicy(w, c)
      if (!p) throw problem('not_found', 'The table has no warm policy.')
      throw problem('policy_binding_ok', 'The policy still belongs to the table at its name.')
    },
    startWarmupRun: (c) => {
      const w = need(c.s, 'manual')
      if (w.runs.some((r) => r.state === 'running' || r.state === 'paused'))
        throw problem('warmup_run_in_progress', 'A run is in progress.')
      const id = w.nextRunId++
      const now = new Date().toISOString()
      const run: S['WarmupRun'] = {
        id,
        taskId: null,
        state: 'running',
        paused: false,
        pauseReason: null,
        startedBy: c.s.session?.username ?? 'system',
        startedAt: now,
        finishedAt: null,
        totals: {
          relations: 0,
          blocksRead: 0,
          secondsReading: 0,
          chunks: 0,
          chunksLocked: 0,
          chunksTimeout: 0,
          secondsGaveWay: 0,
        },
        items: [],
        relations: null,
      }
      w.runs = [run, ...w.runs]
      return startTask(c, 'memory.run', { type: 'warmup', id: 'run' }, [
        'Plan the run',
        'Warm',
        'Record the run',
      ])
    },
    listWarmupRuns: (c) => {
      const w = need(c.s, 'manual')
      const state = c.url.searchParams.get('state')
      return ok({ items: w.runs.filter((r) => !state || r.state === state), nextCursor: null })
    },
    getWarmupRun: (c) => {
      need(c.s, 'manual')
      return ok({ ...runOf(c), relations: [] })
    },
    pauseWarmupRun: (c) => {
      const w = need(c.s, 'manual')
      const r = runOf(c)
      if (r.state !== 'running' && r.state !== 'paused')
        throw problem('warmup_run_finished', 'The run is finished.')
      const next = { ...r, paused: true, state: 'paused' as const }
      w.runs = w.runs.map((x) => (x.id === r.id ? next : x))
      return ok(next)
    },
    resumeWarmupRun: (c) => {
      const w = need(c.s, 'manual')
      const r = runOf(c)
      if (r.state !== 'running' && r.state !== 'paused')
        throw problem('warmup_run_finished', 'The run is finished.')
      const next = { ...r, paused: false, state: 'running' as const, pauseReason: null }
      w.runs = w.runs.map((x) => (x.id === r.id ? next : x))
      return ok(next)
    },
    computeMemoryAdvice: (c) => {
      need(c.s, 'advice')
      return ok({
        adviceId: 'mock-advice',
        revision: 'mock',
        generatedAt: new Date().toISOString(),
        assumptions: { budgetPercent: 50, serverMemoryCeilingPercent: 50, profile: 'balanced' },
        servers: [],
        summary: 'No server to advise in the mock.',
      })
    },
    calculateMemory: (c) => {
      const b = (c.body ?? {}) as { fresh?: boolean }
      if (b.fresh) need(c.s, 'manual')
      return ok({ generatedAt: new Date().toISOString(), figuresObservedAt: null, servers: [] })
    },
    applyMemoryAdvice: (c) => {
      need(c.s, 'advice')
      return startTask(c, 'memory.apply', { type: 'memory', id: 'apply' }, [
        'Check the plan',
        'Stage the memory settings',
        'Record',
      ])
    },
    revertStagedMemory: (c) => {
      warmupOf(c.s)
      throw problem('nothing_staged', 'Nothing is staged.')
    },
    getAutoPrewarm: (c) => {
      const w = need(c.s, 'autoPrewarm')
      const servers = c.s.servers.map((sv) => ({
        serverId: sv.id,
        loaded: true,
        workerSlotsNeeded: 10,
        workerSlotsAvailable: 16,
        autoprewarm: true,
        autoprewarmIntervalSeconds: 300,
        restartPending: false,
        instances: [1].map((instanceId) => {
          const database = w.loading[`${sv.id}/${instanceId}`] ?? null
          return {
            instanceId,
            state: database === null ? ('idle' as const) : ('loading' as const),
            database,
          }
        }),
      }))
      return ok({
        libraryInList: servers.length > 0,
        observedAt: new Date().toISOString(),
        servers,
      })
    },
    stopAutoPrewarm: (c) => {
      const w = need(c.s, 'autoPrewarm')
      const b = (c.body ?? {}) as {
        reason?: string
        confirm?: boolean
        instances?: { serverId: string; instanceId: number }[] | null
      }
      if (!b.reason || b.confirm !== true)
        throw validationFailed([
          { field: '/confirm', message: 'must be true, with a reason', code: 'required' },
        ])
      const wanted = b.instances ?? c.s.servers.map((sv) => ({ serverId: sv.id, instanceId: 1 }))
      for (const t of wanted) {
        if (!c.s.servers.some((sv) => sv.id === t.serverId))
          throw validationFailed([
            {
              field: '/instances',
              message: 'names a server that is not in the cluster',
              code: 'unknown',
            },
          ])
      }
      const items = wanted.map((t) => {
        const key = `${t.serverId}/${t.instanceId}`
        const running = key in w.loading
        delete w.loading[key]
        return running
          ? {
              serverId: t.serverId,
              instanceId: t.instanceId,
              outcome: 'stopped' as const,
              workersEnded: 1,
              reason: null,
            }
          : {
              serverId: t.serverId,
              instanceId: t.instanceId,
              outcome: 'noLoadRunning' as const,
              workersEnded: 0,
              reason: null,
            }
      })
      return ok({ items })
    },
    getHostReport: (c) => {
      need(c.s, null)
      const w = warmupOf(c.s)
      return ok(
        w.hostReadAt
          ? { generatedAt: w.hostReadAt, servers: hostServers(c.s) }
          : { generatedAt: null, servers: [] },
      )
    },
    refreshHostReport: (c) => {
      need(c.s, null)
      const w = warmupOf(c.s)
      w.hostReadAt = new Date().toISOString()
      return ok({ generatedAt: w.hostReadAt, servers: hostServers(c.s) })
    },
    getWalDirectory: (c) => {
      const id = c.params.serverId ?? ''
      if (!c.s.servers.some((x) => x.id === id)) throw problem('not_found', 'No such server.')
      const mounted = warmupOf(c.s).walMounted === true
      return ok({
        serverId: id,
        walRoot: '/var/lib/kingres/wal',
        mounted,
        mountSource: mounted ? '/dev/sdb1' : null,
        filesystemType: mounted ? 'ext4' : null,
        owner: null,
        instances: mounted
          ? [
              {
                instanceId: 1,
                walPath: '/data/instances/1/pgdata/pg_wal',
                walBytes: 1_073_741_824,
                linkTarget: null,
                marker: null,
              },
            ]
          : [],
        freeBytes: mounted ? 107_374_182_400 : null,
        neededBytes: mounted ? 6_442_450_944 : null,
        sameDeviceAsData: mounted ? false : null,
        move: null,
      })
    },
    moveWalDirectory: (c) => {
      need(c.s, 'walMove')
      throw problem('wal_directory_unusable', 'No device is mounted at /var/lib/kingres/wal.', {
        reasons: [
          {
            code: 'not_a_mount_point',
            object: '/var/lib/kingres/wal',
            message: 'Nothing is mounted there.',
          },
        ],
      })
    },
    checkSetupMemory: (c) => {
      const q = ((c.body ?? {}) as { memoryQuota?: S['MemoryQuota'] | null }).memoryQuota
      return ok({ reasons: [], warnings: [], ...(q ? { memory: setupFigures(q, 65_536) } : {}) })
    },
  }
}
