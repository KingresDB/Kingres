// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The 13 operations of the tag `Extensions` (contract 0.35.0, phase 15) for the mock API, and the lock check that the existing
// feature operations (distribute, move, ledger, storage, time partitions, approximate aggregates) make. The mock behaves as the
// design and the contract say: the registry decides, the plan names the blockers (`featureInUse`, `featureLocked`,
// `libraryNotPreloaded`, `packageMissing`, `hasDependents` ...), a request that the plan would refuse is refused with the problem
// code and the `KE` SQLSTATE of the contract, there is no cascade, and an extension that locks a feature keeps the matching
// operations refused (409 `feature_locked`, KE007) while it is on. The `?extensions=` switches (mocks/switches.ts) reach the
// states that are hard to reach by hand.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, ok, problem, validationFailed, type Ctx, type Handler } from './http'
import { analyticsOf } from './analytics'
import { createTask, type DbRec, type MockState } from './state'
import {
  FIXED_PRELOAD,
  REGISTRY_REVISION,
  buildRegistry,
  createExtensionsState,
  type ExtensionsState,
  type RegistryEntry,
} from './extensions-data'

type S = components['schemas']
type Feature = S['FeatureName']
type Blocker = S['SwitchBlocker']

export function extensionsOf(s: MockState): ExtensionsState {
  s.extensions ??= createExtensionsState(s.servers.map((x) => x.id))
  return s.extensions
}

/** `Problem.reasons` has the shape of `blockers` (code, object, message): one entry for each object that is named. */
function reasonsOf(
  code: string,
  objects: string[],
): { code: string; object: string; message: string }[] {
  return objects.map((object) => ({ code, object, message: object }))
}

function dbOf(s: MockState, name: string): DbRec {
  const rec = s.databases.find((d) => d.info.name === name)
  if (!rec) throw problem('not_found', `Database "${name}" does not exist.`)
  return rec
}

/** Exported so that a test can add an entry that the fixtures do not have. */
export const registry = buildRegistry()
const regEntry = (name: string): RegistryEntry | undefined => registry.find((e) => e.name === name)

const serverIds = (s: MockState): string[] => s.servers.map((x) => x.id)

// --- the feature set ------------------------------------------------------------------------------------

const NOUN: Record<Feature, [string, string]> = {
  sharding: ['distributed table', 'distributed tables'],
  moves: ['bucket move', 'bucket moves'],
  timepart: ['time-partition policy', 'time-partition policies'],
  columnar: ['columnar table', 'columnar tables'],
  ledger: ['ledger table', 'ledger tables'],
  sketch: ['approximate-aggregate setting', 'approximate-aggregate settings'],
  pushdown: ['shipped extension object', 'shipped extension objects'],
}
const REMEDY: Record<Feature, string> = {
  sharding: 'Undistribute them first.',
  moves: 'Wait for the moves to end first.',
  timepart: 'Turn the policies off first.',
  columnar: 'Convert the tables back to heap tables first.',
  ledger: 'Turn the ledger off for them first.',
  sketch: 'Turn the approximate aggregates off first.',
  pushdown: 'Turn the shipping of extension objects off first.',
}
const FEATURES: Feature[] = [
  'sharding',
  'moves',
  'timepart',
  'columnar',
  'ledger',
  'sketch',
  'pushdown',
]

/** What the database uses of a feature, read live from the mock catalogues (nothing is stored). */
function inUse(s: MockState, rec: DbRec, f: Feature): string[] {
  const db = rec.info.name
  const named = (t: { schema: string; name: string }) => `${t.schema}.${t.name}`
  if (f === 'sharding')
    return rec.tables
      .filter((t) => t.classes.includes('distributed') || t.classes.includes('reference'))
      .map(named)
  if (f === 'columnar')
    return rec.tables.filter((t) => t.storage?.accessMethod === 'columnar').map(named)
  if (f === 'ledger') return rec.tables.filter((t) => t.classes.includes('ledger')).map(named)
  if (f === 'timepart')
    return Object.keys(analyticsOf(s).policies)
      .filter((k) => k.startsWith(`${db}/`))
      .map((k) => k.slice(db.length + 1))
  if (f === 'sketch') return analyticsOf(s).aggregates[db]?.enabled ? [db] : []
  return []
}

/** The lock an installed extension puts on a feature in this database: `[extension, reason]` or null. */
function lockOf(s: MockState, db: string, f: Feature): [string, string] | null {
  for (const name of Object.keys(extensionsOf(s).installed[db] ?? {})) {
    const e = regEntry(name)
    if (e?.locks.includes(f))
      return [name, e.compatibility.conflicts[0]?.text ?? `${name} cannot live next to ${f}.`]
  }
  return null
}

export function featureSet(s: MockState, db: string): S['DatabaseFeatureSet'] {
  const rec = dbOf(s, db)
  return {
    databaseName: db,
    source: 'catalogues',
    features: FEATURES.map((f) => {
      const used = inUse(s, rec, f)
      const lock = lockOf(s, db, f)
      if (!lock && extensionsOf(s).knobs.unknownFeatures.has(f))
        return {
          feature: f,
          state: 'unknown',
          known: false,
          inUseCount: null,
          inUseObjects: [],
          lockedBy: null,
          lockReason: null,
          basis: 'catalogues',
        } satisfies S['FeatureState']
      return {
        feature: f,
        state: lock ? 'locked' : used.length > 0 ? 'inUse' : 'free',
        known: true,
        inUseCount: used.length,
        inUseObjects: used.slice(0, 20),
        lockedBy: lock ? lock[0] : null,
        lockReason: lock ? lock[1] : null,
        basis: 'catalogues',
      } satisfies S['FeatureState']
    }),
  }
}

/** 409 `feature_locked` (KE007) when the feature is locked by an extension: the check every feature operation makes first. */
export function assertFeatureFree(s: MockState, db: string, f: Feature): void {
  const lock = lockOf(s, db, f)
  // Fail closed: a feature whose use could not be read on every server is not free.
  if (!lock && extensionsOf(s).knobs.unknownFeatures.has(f))
    throw problem(
      'feature_locked',
      `The use of ${f} could not be checked on every server, so the action is refused.`,
      { sqlState: 'KE006' },
    )
  if (!lock) return
  throw problem(
    'feature_locked',
    `Feature ${f} is locked in this database by extension ${lock[0]}: ${lock[1]} Switch ${lock[0]} off first.`,
    { sqlState: 'KE007', reasons: reasonsOf('feature_locked', [lock[0]]) },
  )
}

// --- the preload list -----------------------------------------------------------------------------------

function rankOf(lib: string): number {
  return registry.find((e) => e.preloadLibraries.includes(lib))?.preloadRank ?? 1000
}
const effective = (x: ExtensionsState): string[] => [...FIXED_PRELOAD, ...x.preload.extra]

function preloadView(s: MockState): S['PreloadLibraries'] {
  const x = extensionsOf(s)
  const missing = x.knobs.unreachable
  const eff = effective(x)
  return {
    fixed: FIXED_PRELOAD,
    extra: x.preload.extra,
    effective: eff,
    servers: serverIds(s)
      .filter((id) => !missing.includes(id))
      .map((id) => {
        const run = x.preload.running[id] ?? []
        const conf = x.preload.configured[id] ?? []
        return {
          serverId: id,
          configured: conf,
          running: run,
          pendingRestart: run.join() !== conf.join(),
          differs: conf.join() !== eff.join(),
          instances: [
            {
              instanceId: 1,
              role: 'primary' as const,
              shardGroupId: 0,
              state: 'running' as const,
              configured: conf,
              running: run,
              pendingRestart: run.join() !== conf.join(),
            },
          ],
        }
      }),
    ...(missing.length > 0
      ? {
          partial: true,
          missingServers: missing.map((serverId) => ({ serverId, reason: 'unreachable' as const })),
        }
      : {}),
  }
}

function restartPlan(
  s: MockState,
  direction: 'add' | 'remove',
  library: string,
): S['PreloadRestartPlan'] {
  const x = extensionsOf(s)
  const steps: S['PreloadRestartStep'][] = []
  let n = 1
  const todo = (id: string) =>
    direction === 'add' ? !(x.preload.running[id] ?? []).includes(library) : true
  for (const g of s.groups) {
    if (g.primaryServerId && todo(g.primaryServerId))
      steps.push({
        serverId: g.primaryServerId,
        instanceId: n++,
        role: 'primary',
        shardGroupId: g.id,
        outage: g.standbyServerIds.length === 0,
      })
    for (const id of g.standbyServerIds)
      if (todo(id))
        steps.push({
          serverId: id,
          instanceId: n++,
          role: 'standby',
          shardGroupId: g.id,
          outage: false,
        })
  }
  return { direction, steps }
}

// --- the blockers of a switch --------------------------------------------------------------------------

const blocker = (b: Partial<Blocker> & Pick<Blocker, 'code' | 'reason' | 'remedy'>): Blocker => ({
  count: b.objects?.length ?? 0,
  objects: [],
  ...b,
})

function blockersFor(
  s: MockState,
  rec: DbRec,
  e: RegistryEntry | undefined,
  name: string,
  state: 'on' | 'off',
): Blocker[] {
  const x = extensionsOf(s)
  const db = rec.info.name
  const out: Blocker[] = []
  if (!e)
    return [
      blocker({
        code: 'extensionNotListed',
        reason: `${name} is not in the registry.`,
        remedy: 'Only registry extensions can be installed.',
        sqlState: 'KE001',
        basis: 'registry',
      }),
    ]
  const installed = x.installed[db]?.[name]
  if (state === 'off') {
    if (!installed)
      return [
        blocker({
          code: 'notInstalled',
          reason: `${name} is not installed in this database.`,
          remedy: 'Nothing to turn off.',
          basis: 'servers',
        }),
      ]
    const deps = x.dependents[`${db}/${name}`] ?? []
    if (deps.length > 0)
      out.push(
        blocker({
          code: 'hasDependents',
          reason: `${name} is used by ${deps.length} object${deps.length === 1 ? '' : 's'}.`,
          remedy: 'Remove or change the objects that use it first. There is no cascade.',
          count: deps.length,
          objects: deps.slice(0, 50).map((d) => `${d.kind} ${d.name}`),
          sqlState: 'KE008',
          basis: 'servers',
        }),
      )
    return out
  }
  if (e.status === 'refused')
    return [
      blocker({
        code: 'extensionRefused',
        reason: e.reason ?? `The registry refuses ${name}.`,
        remedy:
          'This extension is not offered. Use the KingresDB feature that covers the same ground.',
        sqlState: e.sqlState,
        basis: 'registry',
      }),
    ]
  // an extension that exists on some servers only is completed by the install, never refused as already installed
  if (installed && !partialServers(x, name).length)
    out.push(
      blocker({
        code: 'alreadyInstalled',
        reason: `${name} is already installed in this database on every server.`,
        remedy: 'Nothing to turn on.',
        count: serverIds(s).length,
        objects: serverIds(s),
        basis: 'servers',
      }),
    )
  if (x.knobs.notChecked)
    out.push(
      blocker({
        code: 'notChecked',
        reason: 'A check of the switch could not be made on every server.',
        remedy: 'Bring every server back and try again. Nothing is allowed that was not checked.',
        basis: 'servers',
      }),
    )
  if (x.knobs.old)
    out.push(
      blocker({
        code: 'unsupportedHere',
        reason:
          'This database has no cluster-wide install of extensions: an extension is switched on, updated and off through the sharding extension of the database, on every node, and sharding is off in this database.',
        remedy:
          'Switch sharding on for the database (the sharding setting of the database), or use a database that has it on; then try again.',
        basis: 'servers',
      }),
    )
  for (const id of x.knobs.unreachable)
    out.push(
      blocker({
        code: 'serverUnreachable',
        reason: `Server ${id} cannot be read.`,
        remedy: 'Bring the server back first.',
        objects: [id],
        basis: 'servers',
      }),
    )
  const lacking = serverIds(s).filter((id) => x.knobs.noPackage.has(`${name}@${id}`))
  if (lacking.length > 0)
    out.push(
      blocker({
        code: 'packageMissing',
        reason: `The files of ${name} are missing on server ${lacking.join(', ')}.`,
        remedy: `Install the package of ${name} on ${lacking.length === 1 ? 'that server' : 'those servers'}.`,
        count: lacking.length,
        objects: lacking,
        sqlState: 'KE004',
        basis: 'servers',
      }),
    )
  const changed = serverIds(s).filter((id) => x.knobs.changed.has(`${name}@${id}`))
  if (changed.length > 0 || x.knobs.mismatch.has(name))
    out.push(
      blocker({
        code: 'versionDiffers',
        reason: `The files of ${name} differ from the tested build on server ${(changed.length > 0 ? changed : serverIds(s).slice(-1)).join(', ')}.`,
        remedy: 'Install the bundled package again on that server.',
        count: Math.max(changed.length, 1),
        objects: changed,
        sqlState: 'KE003',
        basis: 'servers',
      }),
    )
  if (e.needsPreload) {
    const lib = e.preloadLibraries[0] ?? name
    const notLoaded = serverIds(s).filter((id) => !(x.preload.running[id] ?? []).includes(lib))
    if (notLoaded.length > 0)
      out.push(
        blocker({
          code: 'libraryNotPreloaded',
          reason: `Library ${lib} is not loaded on server ${notLoaded.join(', ')}.`,
          remedy:
            'Add the library to the preload list (a restart is needed), then turn the extension on.',
          count: notLoaded.length,
          objects: notLoaded,
          sqlState: 'KE004',
          basis: 'servers',
        }),
      )
  }
  for (const f of e.needsFree) {
    if (x.knobs.unknownFeatures.has(f)) {
      out.push(
        blocker({
          code: 'notChecked',
          reason: `The use of ${f} could not be checked on every server.`,
          remedy: 'Bring every server back and try again. Nothing is allowed that was not checked.',
          basis: 'servers',
        }),
      )
      continue
    }
    const lock = lockOf(s, db, f)
    if (lock) {
      out.push(
        blocker({
          code: 'featureLocked',
          reason: `Feature ${f} is locked in this database by ${lock[0]}.`,
          remedy: `Switch ${lock[0]} off first.`,
          sqlState: 'KE007',
          basis: 'catalogues',
        }),
      )
      continue
    }
    const used = inUse(s, rec, f)
    if (used.length > 0) {
      const [one, many] = NOUN[f]
      out.push(
        blocker({
          code: 'featureInUse',
          reason: `This database has ${used.length} ${used.length === 1 ? one : many}.`,
          remedy: REMEDY[f],
          count: used.length,
          objects: used.slice(0, 20),
          sqlState: 'KE006',
          basis: 'catalogues',
        }),
      )
    }
  }
  return out
}

function planOf(
  s: MockState,
  rec: DbRec,
  name: string,
  state: 'on' | 'off',
): S['ExtensionSwitchPlan'] {
  const e = regEntry(name)
  const blockers = blockersFor(s, rec, e, name, state)
  const x = extensionsOf(s)
  const ok_ = (n: string, detail: string): S['PlanCheck'] => ({ name: n, state: 'ok', detail })
  const checks: S['PlanCheck'][] = []
  if (e && state === 'on') {
    const fails = (code: string) => blockers.some((b) => b.code === code)
    checks.push(ok_('Registry', `${name} is in the registry (status ${e.status}).`))
    if (fails('notChecked'))
      checks.push({
        name: 'Features in use',
        state: 'notChecked',
        detail: 'Could not be checked on every server.',
      })
    checks.push(
      fails('packageMissing') || fails('versionDiffers')
        ? { name: 'Packages on every server', state: 'failed', detail: 'See the blockers.' }
        : ok_('Packages on every server', 'The files are present and match the tested build.'),
    )
    if (e.needsPreload)
      checks.push(
        fails('libraryNotPreloaded')
          ? {
              name: 'Preload library',
              state: 'failed',
              detail: `${e.preloadLibraries[0] ?? name} is not loaded everywhere.`,
            }
          : ok_('Preload library', 'The library is loaded on every server.'),
      )
    checks.push(ok_('Worker and slot budget', 'Enough background workers and slots.'))
    checks.push(
      ok_('Version agreement', `Version ${e.versions[0]?.defaultVersion ?? ''} on every server.`),
    )
  } else if (e) {
    checks.push(ok_('Registry', `${name} is in the registry.`))
    checks.push(
      blockers.some((b) => b.code === 'hasDependents')
        ? { name: 'Dependents', state: 'failed', detail: 'Objects use the extension.' }
        : ok_('Dependents', 'Nothing depends on the extension on any server.'),
    )
  }
  // Set only for state on, when the library is not loaded everywhere; always null for off (planPreloadLibraries answers that).
  let restart: S['PreloadRestartPlan'] | null = null
  if (e?.needsPreload && state === 'on' && blockers.some((b) => b.code === 'libraryNotPreloaded'))
    restart = restartPlan(s, 'add', e.preloadLibraries[0] ?? name)
  return {
    extensionName: name,
    state,
    allowed: blockers.length === 0,
    version:
      state === 'on'
        ? (e?.versions[0]?.defaultVersion ?? null)
        : (x.installed[rec.info.name]?.[name]?.version ?? null),
    checks,
    locksApplied: state === 'on' && e ? e.locks : [],
    blockers,
    restartPlan: restart,
  }
}

// --- the catalogue --------------------------------------------------------------------------------------

type Digest = S['ExtensionServerState']['digestState']
/** The state of the bundled files of an extension on a server (the digest check). plpgsql is built in: there are no files. */
function digestOf(x: ExtensionsState, e: RegistryEntry, id: string): Digest {
  if (e.status === 'refused' || e.name === 'plpgsql') return 'notApplicable'
  if (x.knobs.noPackage.has(`${e.name}@${id}`)) return 'missing'
  if (x.knobs.changed.has(`${e.name}@${id}`)) return 'mismatch'
  return 'match'
}
function worst(list: Digest[]): Digest {
  for (const bad of ['missing', 'mismatch', 'unknown'] as const) if (list.includes(bad)) return bad
  return list.every((d) => d === 'notApplicable') ? 'notApplicable' : 'match'
}

/** The servers that lack an extension that exists on the others (made with SQL, for example by pg_restore): the knob `partial` holds `extension@server`. */
function partialServers(x: ExtensionsState, name: string): string[] {
  return [...x.knobs.partial]
    .filter((k) => k.startsWith(`${name}@`))
    .map((k) => k.slice(name.length + 1))
}

function catalogue(s: MockState, db: string): S['DatabaseExtensionCatalogue'] {
  const rec = dbOf(s, db)
  const x = extensionsOf(s)
  const missing = x.knobs.unreachable
  return {
    databaseName: db,
    revision: REGISTRY_REVISION,
    items: registry.map((e) => {
      const inst = x.installed[db]?.[e.name]
      const on = blockersFor(s, rec, e, e.name, 'on')
      const off = inst ? blockersFor(s, rec, e, e.name, 'off') : []
      return {
        name: e.name,
        summary: e.summary,
        description: e.description,
        extensionConflicts: e.extensionConflicts,
        status: e.status,
        installed: Boolean(inst),
        version: inst?.version ?? null,
        targetVersion: e.versions[0]?.defaultVersion ?? null,
        reason: e.reason,
        sqlState: e.sqlState,
        overlaps: e.overlaps,
        preloadLibraries: e.preloadLibraries,
        bundled: e.bundled,
        digestState: worst(serverIds(s).map((id) => digestOf(x, e, id))),
        servers: serverIds(s).map((id) => ({
          serverId: id,
          digestState: digestOf(x, e, id),
          available: !x.knobs.noPackage.has(`${e.name}@${id}`) && !missing.includes(id),
          installedVersion: partialServers(x, e.name).includes(id) ? null : (inst?.version ?? null),
          packageMatches: x.knobs.noPackage.has(`${e.name}@${id}`)
            ? null
            : !x.knobs.changed.has(`${e.name}@${id}`),
        })),
        compatibility: e.compatibility,
        scope: e.needsPreload ? ('cluster' as const) : ('database' as const),
        switch: inst
          ? {
              canTurnOn: partialServers(x, e.name).length > 0 && on.length === 0,
              canTurnOff: off.length === 0,
              blockers: off,
            }
          : { canTurnOn: on.length === 0, canTurnOff: false, blockers: on },
      }
    }),
    ...(missing.length > 0
      ? {
          partial: true,
          missingServers: missing.map((serverId) => ({ serverId, reason: 'unreachable' as const })),
        }
      : {}),
  }
}

// --- the tasks -----------------------------------------------------------------------------------------

function busy(s: MockState, db: string): boolean {
  return s.tasks.some(
    (t) =>
      t.task.state === 'running' &&
      t.task.kind.startsWith('extension.') &&
      t.task.subject?.id.startsWith(`${db}/`),
  )
}

function failWith(
  x: ExtensionsState,
): { fraction: number; code: string; message: string } | undefined {
  const code = x.knobs.failWith
  x.knobs.failWith = null
  return code
    ? { fraction: 0.6, code, message: `The task failed with ${code}. Nothing was changed.` }
    : undefined
}

function stepsFor(s: MockState, kind: 'install' | 'update' | 'remove'): string[] {
  const ids = serverIds(s)
  if (kind === 'remove')
    return [
      'Check the dependents',
      'Drop the extension on every node',
      ...ids.map((i) => `Read back on server ${i}`),
    ]
  return [
    'Check the registry',
    ...ids.map((i) => `Check the packages on server ${i}`),
    ...ids.map((i) => `Check the requirements on server ${i}`),
    ...(kind === 'update' ? ['Take a restore point'] : []),
    'Create the extension on every node',
    ...ids.map((i) => `Read back on server ${i}`),
    'Record the extension',
  ]
}

/** The refusals before a task exists, in the order the contract lists them. */
function refuseInstall(s: MockState, rec: DbRec, name: string): void {
  const x = extensionsOf(s)
  if (x.knobs.old)
    throw problem(
      'unsupported_operation',
      'This cluster has no cluster-wide extension install yet.',
    )
  const e = regEntry(name)
  if (!e)
    throw problem('extension_not_listed', `${name} is not in the registry.`, { sqlState: 'KE001' })
  if (e.status === 'refused')
    throw problem('extension_refused', `${e.reason ?? 'The registry refuses this extension.'}`, {
      sqlState: 'KE002',
    })
  if (x.installed[rec.info.name]?.[name] && !partialServers(x, name).length)
    throw problem('already_exists', `${name} is already installed in this database.`)
  if (busy(s, rec.info.name))
    throw problem('operation_in_progress', 'Another extension task runs on this database.')
  const b = blockersFor(s, rec, e, name, 'on')[0]
  if (!b) return
  const extra = { sqlState: b.sqlState ?? undefined, reasons: reasonsOf(b.code, b.objects) }
  if (b.code === 'featureInUse' || b.code === 'featureLocked')
    throw problem('feature_locked', `${b.reason} ${b.remedy}`, extra)
  if (b.code === 'versionDiffers') throw problem('extension_version_mismatch', b.reason, extra)
  throw problem('server_requirement_missing', `${b.reason} ${b.remedy}`, extra)
}

function install(c: Ctx): ReturnType<Handler> {
  const rec = dbOf(c.s, c.params.databaseName ?? '')
  const b = (c.body ?? {}) as S['InstallExtensionRequest']
  refuseInstall(c.s, rec, b.name)
  const x = extensionsOf(c.s)
  const e = regEntry(b.name)!
  const version = b.version ?? e.versions[0]?.defaultVersion ?? '1.0'
  if (b.version && !e.versions.some((v) => v.versions.includes(b.version!)))
    throw problem(
      'extension_not_listed',
      `Version ${b.version} of ${b.name} is not in the registry.`,
      { sqlState: 'KE001' },
    )
  return accepted(
    createTask(c.s, {
      kind: 'extension.install',
      subject: { type: 'extension', id: `${rec.info.name}/${b.name}` },
      steps: stepsFor(c.s, 'install'),
      failAt: failWith(x),
      apply: () => {
        x.installed[rec.info.name] ??= {}
        x.installed[rec.info.name]![b.name] = {
          version: x.installed[rec.info.name]![b.name]?.version ?? version,
          schema: b.schema ?? x.installed[rec.info.name]![b.name]?.schema ?? 'public',
        }
        for (const id of partialServers(x, b.name)) x.knobs.partial.delete(`${b.name}@${id}`)
      },
    }),
  )
}

function update(c: Ctx): ReturnType<Handler> {
  const rec = dbOf(c.s, c.params.databaseName ?? '')
  const name = c.params.extensionName ?? ''
  const b = (c.body ?? {}) as S['UpdateExtensionRequest']
  const x = extensionsOf(c.s)
  if (x.knobs.old)
    throw problem('unsupported_operation', 'This cluster has no cluster-wide extension update yet.')
  const inst = x.installed[rec.info.name]?.[name]
  if (!inst) throw problem('not_found', `${name} is not installed in this database.`)
  const e = regEntry(name)
  if (!e?.versions.some((v) => v.versions.includes(b.version)))
    throw problem(
      'extension_version_mismatch',
      `The registry has no tested path from ${inst.version} to ${b.version}.`,
      { sqlState: 'KE003' },
    )
  if (busy(c.s, rec.info.name))
    throw problem('operation_in_progress', 'Another extension task runs on this database.')
  return accepted(
    createTask(c.s, {
      kind: 'extension.update',
      subject: { type: 'extension', id: `${rec.info.name}/${name}` },
      steps: stepsFor(c.s, 'update'),
      failAt: failWith(x),
      apply: () => {
        inst.version = b.version
      },
    }),
  )
}

function remove(c: Ctx): ReturnType<Handler> {
  const rec = dbOf(c.s, c.params.databaseName ?? '')
  const name = c.params.extensionName ?? ''
  const x = extensionsOf(c.s)
  if (!x.installed[rec.info.name]?.[name])
    throw problem('not_found', `${name} is not installed in this database.`)
  const deps = x.dependents[`${rec.info.name}/${name}`] ?? []
  if (c.url.searchParams.get('dryRun') === 'true')
    return ok({
      extensionName: name,
      canRemove: deps.length === 0,
      count: deps.length,
      dependents: deps.slice(0, 50),
    } satisfies S['ExtensionRemovalPlan'])
  if (x.knobs.old)
    throw problem(
      'unsupported_operation',
      'This cluster has no cluster-wide extension removal yet.',
    )
  if (deps.length > 0)
    throw problem(
      'extension_has_dependents',
      `${name} is used by ${deps.length} object${deps.length === 1 ? '' : 's'}. There is no cascade.`,
      {
        sqlState: 'KE008',
        reasons: reasonsOf(
          'extension_has_dependents',
          deps.slice(0, 50).map((d) => `${d.kind} ${d.name}`),
        ),
      },
    )
  if (busy(c.s, rec.info.name))
    throw problem('operation_in_progress', 'Another extension task runs on this database.')
  return accepted(
    createTask(c.s, {
      kind: 'extension.remove',
      subject: { type: 'extension', id: `${rec.info.name}/${name}` },
      steps: stepsFor(c.s, 'remove'),
      failAt: failWith(x),
      apply: () => {
        delete x.installed[rec.info.name]?.[name]
      },
    }),
  )
}

function preloadSteps(s: MockState, restart: boolean): string[] {
  const ids = serverIds(s)
  return [
    ...ids.map((i) => `Check the libraries on server ${i}`),
    ...(restart ? [] : []),
    ...ids.map((i) => `Write the list on server ${i}`),
    'Record the list',
    ...(restart
      ? s.groups
          .flatMap((g) => [g.primaryServerId, ...g.standbyServerIds])
          .filter(Boolean)
          .map((i, n) => `Restart instance ${n + 1} on server ${i}`)
      : []),
    'Read back',
  ]
}

function setPreload(c: Ctx): ReturnType<Handler> {
  const x = extensionsOf(c.s)
  const b = (c.body ?? {}) as S['PreloadUpdateRequest']
  const errors: { field: string; message: string }[] = []
  const known = new Set(registry.flatMap((e) => e.preloadLibraries))
  b.libraries.forEach((lib, i) => {
    if (FIXED_PRELOAD.includes(lib))
      errors.push({ field: `/libraries/${i}`, message: 'A fixed library is never sent.' })
    else if (!known.has(lib))
      errors.push({ field: `/libraries/${i}`, message: 'Not a registry library.' })
    else if (b.libraries.indexOf(lib) !== i)
      errors.push({ field: `/libraries/${i}`, message: 'Listed twice.' })
  })
  if (b.restart && b.acknowledgeDowntime !== true)
    errors.push({
      field: '/acknowledgeDowntime',
      message: 'Must be true when the instances restart.',
    })
  if (errors.length > 0) throw validationFailed(errors)
  const removed = x.preload.extra.filter((l) => !b.libraries.includes(l))
  for (const lib of removed) {
    const users = Object.entries(x.installed).flatMap(([db, list]) =>
      Object.keys(list)
        .filter((n) => regEntry(n)?.preloadLibraries.includes(lib))
        .map((n) => `${db}/${n}`),
    )
    if (users.length > 0)
      throw problem(
        'extension_has_dependents',
        `Library ${lib} is needed by ${users.join(', ')}.`,
        { sqlState: 'KE008', reasons: reasonsOf('extension_has_dependents', users) },
      )
  }
  for (const id of x.knobs.unreachable)
    throw problem('server_requirement_missing', `Server ${id} cannot be read.`, {
      sqlState: 'KE004',
    })
  for (const lib of b.libraries)
    for (const id of serverIds(c.s))
      if (x.knobs.noPackage.has(`${lib}@${id}`))
        throw problem('server_requirement_missing', `Library ${lib} is missing on server ${id}.`, {
          sqlState: 'KE004',
        })
  if (
    c.s.tasks.some(
      (t) =>
        t.task.state === 'running' &&
        (t.task.kind === 'preload.update' || t.task.kind.startsWith('config.')),
    )
  )
    throw problem('operation_in_progress', 'A configuration or preload task runs.')
  const list = [...b.libraries].sort((p, q) => rankOf(p) - rankOf(q))
  return accepted(
    createTask(c.s, {
      kind: 'preload.update',
      subject: { type: 'cluster', id: 'preload' },
      steps: preloadSteps(c.s, b.restart === true),
      failAt: failWith(x),
      apply: () => {
        x.preload.extra = list
        for (const id of serverIds(c.s)) {
          x.preload.configured[id] = [...FIXED_PRELOAD, ...list]
          if (b.restart === true) x.preload.running[id] = [...FIXED_PRELOAD, ...list]
        }
      },
    }),
  )
}

/** What a new preload list would do: the direction, the blockers, and the restart order (read-only). */
function preloadPlan(s: MockState, b: S['PreloadCheckRequest']): S['PreloadPlan'] {
  const x = extensionsOf(s)
  const known = new Set(registry.flatMap((e) => e.preloadLibraries))
  const errors: { field: string; message: string }[] = []
  b.libraries.forEach((lib, i) => {
    if (FIXED_PRELOAD.includes(lib))
      errors.push({ field: `/libraries/${i}`, message: 'A fixed library is never sent.' })
    else if (!known.has(lib))
      errors.push({ field: `/libraries/${i}`, message: 'Not a registry library.' })
    else if (b.libraries.indexOf(lib) !== i)
      errors.push({ field: `/libraries/${i}`, message: 'Listed twice.' })
  })
  if (errors.length > 0) throw validationFailed(errors)
  const added = b.libraries.filter((l) => !x.preload.extra.includes(l))
  const removed = x.preload.extra.filter((l) => !b.libraries.includes(l))
  const blockers: S['SwitchBlocker'][] = []
  const mixed = added.length > 0 && removed.length > 0
  if (mixed)
    blockers.push(
      blocker({
        code: 'mixedDirection',
        reason: 'The change adds and removes libraries at once.',
        remedy: 'Make two changes: remove first, then add (or the other way round).',
        basis: 'servers',
      }),
    )
  for (const lib of removed) {
    const users = Object.entries(x.installed).flatMap(([db, list]) =>
      Object.keys(list)
        .filter((n) => regEntry(n)?.preloadLibraries.includes(lib))
        .map((n) => `${db}/${n}`),
    )
    if (users.length > 0)
      blockers.push(
        blocker({
          code: 'hasDependents',
          reason: `Library ${lib} is needed by ${users.length} installed extension${users.length === 1 ? '' : 's'}.`,
          remedy: 'Remove the extension first.',
          count: users.length,
          objects: users,
          sqlState: 'KE008',
          basis: 'servers',
        }),
      )
  }
  const none = mixed || (added.length === 0 && removed.length === 0)
  const direction = none ? 'none' : added.length > 0 ? 'add' : 'remove'
  return {
    direction,
    added,
    removed,
    effective: [...FIXED_PRELOAD, ...[...b.libraries].sort((p, q) => rankOf(p) - rankOf(q))],
    allowed: blockers.length === 0,
    blockers,
    restartPlan: none
      ? null
      : restartPlan(
          s,
          added.length > 0 ? 'add' : 'remove',
          added.length > 0 ? (added[0] as string) : (removed[0] as string),
        ),
  }
}

function checkPreload(c: Ctx): ReturnType<Handler> {
  const x = extensionsOf(c.s)
  const b = (c.body ?? {}) as S['PreloadCheckRequest']
  const ids = serverIds(c.s)
  const bad = ids.find((id) => b.libraries.some((l) => x.knobs.noPackage.has(`${l}@${id}`)))
  return accepted(
    createTask(c.s, {
      kind: 'preload.check',
      subject: { type: 'cluster', id: 'preload' },
      steps: ids.map((i) => `Check the libraries on server ${i}`),
      failAt: bad
        ? {
            fraction: 0.5,
            code: 'server_requirement_missing',
            message: `A library is missing on server ${bad}.`,
          }
        : undefined,
      apply: () => {},
    }),
  )
}

function packages(s: MockState): S['ExtensionPackages'] {
  const x = extensionsOf(s)
  const missing = x.knobs.unreachable
  return {
    items: serverIds(s)
      .filter((id) => !missing.includes(id))
      .map((id) => ({
        serverId: id,
        extensions: registry
          .filter((e) => e.status !== 'refused')
          .map((e) => ({
            name: e.name,
            libraryPresent: e.name === 'plpgsql' ? null : !x.knobs.noPackage.has(`${e.name}@${id}`),
            digestState: digestOf(x, e, id),
            version: x.knobs.noPackage.has(`${e.name}@${id}`)
              ? null
              : (e.versions[0]?.defaultVersion ?? null),
            libraryDigest: x.knobs.noPackage.has(`${e.name}@${id}`) ? null : 'a'.repeat(64),
            matches: x.knobs.noPackage.has(`${e.name}@${id}`)
              ? null
              : !x.knobs.changed.has(`${e.name}@${id}`),
          })),
      })),
    ...(missing.length > 0
      ? {
          partial: true,
          missingServers: missing.map((serverId) => ({ serverId, reason: 'unreachable' as const })),
        }
      : {}),
  }
}

export function extensionHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    listExtensionCatalog: () =>
      ok({ revision: REGISTRY_REVISION, items: registry } satisfies S['ExtensionCatalog']),
    // The path /extensions/packages must be registered before /extensions/{extensionName}.
    getExtensionPackages: (c) => ok(packages(c.s)),
    getExtensionCatalogEntry: (c) => {
      const e = regEntry(c.params.extensionName ?? '')
      if (!e) throw problem('not_found', 'The registry has no such extension.')
      return ok(e)
    },
    listDatabaseExtensions: (c) => {
      const rec = dbOf(c.s, c.params.databaseName ?? '')
      const x = extensionsOf(c.s)
      const list = x.installed[rec.info.name] ?? {}
      return ok({
        items: Object.entries(list).map(([name, v]) => {
          const e = regEntry(name)
          return {
            name,
            version: v.version,
            schema: v.schema,
            state: e ? ('managed' as const) : ('unmanaged' as const),
            targetVersion: e?.versions[0]?.defaultVersion ?? null,
            updateAvailable: Boolean(e && e.versions[0]?.defaultVersion !== v.version),
            nodes: serverIds(c.s).map((serverId) => ({
              serverId,
              version: v.version,
              schema: v.schema,
            })),
          }
        }),
      } satisfies S['DatabaseExtensionList'])
    },
    installDatabaseExtension: install,
    getDatabaseExtensionCatalogue: (c) => ok(catalogue(c.s, c.params.databaseName ?? '')),
    updateDatabaseExtension: update,
    removeDatabaseExtension: remove,
    planDatabaseExtensionSwitch: (c) => {
      const rec = dbOf(c.s, c.params.databaseName ?? '')
      const b = (c.body ?? {}) as S['ExtensionSwitchPlanRequest']
      if (b.state !== 'on' && b.state !== 'off')
        throw validationFailed([{ field: '/state', message: 'on or off' }])
      return ok(planOf(c.s, rec, c.params.extensionName ?? '', b.state))
    },
    getDatabaseFeatureSet: (c) => {
      if (extensionsOf(c.s).knobs.noFeatures)
        throw problem('unsupported_operation', 'This server does not report the feature set yet.')
      return ok(featureSet(c.s, c.params.databaseName ?? ''))
    },
    getPreloadLibraries: (c) => ok(preloadView(c.s)),
    setPreloadLibraries: setPreload,
    checkPreloadLibraries: checkPreload,
    planPreloadLibraries: (c) => ok(preloadPlan(c.s, (c.body ?? {}) as S['PreloadCheckRequest'])),
  }
}

/** The operations that need a feature to be free in the database they name, and when (a body test). */
const GUARDS: Partial<Record<OperationId, [Feature, ((b: Record<string, unknown>) => boolean)?]>> =
  {
    distributeTable: ['sharding'],
    distributeSchema: ['sharding'],
    moveSchema: ['moves'],
    splitBucket: ['moves'],
    enableTableLedger: ['ledger'],
    setTableStorage: ['columnar', (b) => b.accessMethod === 'columnar'],
    setPartitionStorage: ['columnar', (b) => b.accessMethod === 'columnar'],
    putPartitionPolicy: ['timepart'],
    configureApproximateAggregates: ['sketch', (b) => b.enabled === true],
  }

/** Wraps the handlers of the feature operations so that a locked feature refuses them first (KE007), as the SQL level does. */
export function withFeatureLocks(
  handlers: Partial<Record<OperationId, Handler>>,
): Partial<Record<OperationId, Handler>> {
  const out = { ...handlers }
  for (const [op, guard] of Object.entries(GUARDS) as [
    OperationId,
    NonNullable<(typeof GUARDS)[OperationId]>,
  ][]) {
    const inner = out[op]
    if (!inner) continue
    out[op] = (c) => {
      const db = c.params.databaseName
      const body = (c.body ?? {}) as Record<string, unknown>
      if (db && c.s.databases.some((d) => d.info.name === db) && (!guard[1] || guard[1](body)))
        assertFeatureFree(c.s, db, guard[0])
      return inner(c)
    }
  }
  return out
}

/** The `?extensions=` switches (see switches.ts). */
export function applyExtensionsSwitch(entry: string, s: MockState): void {
  const x = extensionsOf(s)
  if (entry === 'locked') {
    x.installed.reports ??= {}
    x.installed.reports.fixture_lock = { version: '3.0', schema: 'public' }
  }
  if (entry === 'old') x.knobs.old = true
  if (entry === 'nofeatures') x.knobs.noFeatures = true
  const un = /^unreachable:(.+)$/.exec(entry)
  if (un) x.knobs.unreachable.push(un[1] as string)
  const np = /^nopkg:([a-z_0-9-]+)@(.+)$/.exec(entry)
  if (np) x.knobs.noPackage.add(`${np[1]}@${np[2]}`)
  const ch = /^changed:([a-z_0-9-]+)@(.+)$/.exec(entry)
  if (ch) x.knobs.changed.add(`${ch[1]}@${ch[2]}`)
  const mm = /^mismatch:(.+)$/.exec(entry)
  if (mm) x.knobs.mismatch.add(mm[1] as string)
  const fail = /^fail:([a-z_]+)$/.exec(entry)
  if (fail) x.knobs.failWith = fail[1] as string
  // The library of fixture_preload is configured but the instance of one server has not restarted yet.
  if (entry === 'pending') {
    x.preload.extra = ['pg_stat_statements', 'fixture_preload']
    for (const id of serverIds(s)) x.preload.configured[id] = [...FIXED_PRELOAD, ...x.preload.extra]
    for (const id of serverIds(s).slice(0, 2))
      x.preload.running[id] = [...FIXED_PRELOAD, ...x.preload.extra]
  }
  // The three alerts of extension management (raised by the manager leader): a differing extension, an unmanaged one, a preload list.
  if (entry === 'alerts') {
    const base = Math.max(0, ...s.alerts.map((a) => a.id))
    const raised = new Date().toISOString()
    const mk = (
      n: number,
      kind: 'extensionDiffers' | 'extensionUnmanaged' | 'preloadDiffers',
      title: string,
      message: string,
      db: string | null,
      aspect: string | null,
      server: string | null,
    ) =>
      s.alerts.unshift({
        id: base + n,
        kind,
        severity: 'warning',
        state: 'open',
        title,
        message,
        serverId: server,
        databaseName: db,
        raisedAt: raised,
        subject: {
          serverId: server,
          behindServerId: null,
          shardGroupId: null,
          databaseName: db,
          aspect,
        },
      })
    mk(
      1,
      'extensionDiffers',
      'An extension differs between servers',
      'fixture_index has another version on server 10.0.0.13.',
      'shop',
      'fixture_index',
      null,
    )
    mk(
      2,
      'extensionUnmanaged',
      'An extension was installed outside KingresDB',
      'unknown_ext is installed in reports and is not in the registry.',
      'reports',
      'unknown_ext',
      null,
    )
    mk(
      3,
      'preloadDiffers',
      'The preload list differs between servers',
      'The configured list of server 10.0.0.12 differs from the first server.',
      null,
      null,
      '10.0.0.12',
    )
  }
  // The use of a feature cannot be read on every server (FeatureState unknown; a switch that needs it free is notChecked).
  const unk = /^unknown:([a-z]+)$/.exec(entry)
  if (unk) x.knobs.unknownFeatures.add(unk[1] as string)
  if (entry === 'notchecked') x.knobs.notChecked = true
  // A group with no standby: its primary restarts as an outage.
  if (entry === 'outage') {
    const g = s.groups.find((y) => y.id === 2)
    if (g) g.standbyServerIds = []
  }
  // Dependents on an extension that is otherwise free to remove.
  if (entry === 'dependents')
    x.dependents['reports/fixture_types'] = [
      { kind: 'column', name: 'public.exports.owner_email', serverId: null },
    ]
}
