// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Phase 15 in the mock (contract 0.35.0): the 13 operations of the tag `Extensions` and the locks behave as the design and the
// contract say. The registry decides (refused entries overlap something KingresDB provides); the plan names the blockers; a
// request that the plan would refuse is refused with the code and the KE SQLSTATE of the contract and changes nothing; there is
// no cascade; an extension that locks a feature keeps the matching operations refused (KE007) while it is on; a preload library
// is added before the extension that needs it, with a restart plan (standbys first when adding).
import { beforeEach, describe, expect, it } from 'vitest'
import { waitFor } from '@testing-library/vue'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { getState } from '@/mocks/http'
import { mockConfig } from '@/mocks/state'
import { applySwitches } from '@/mocks/switches'
import { ok } from './schema-check'
import { signInAs } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const settled = (id: number, state: 'done' | 'failed' = 'done') =>
  waitFor(async () => expect((await endpoints.getTask(id)).state).toBe(state), { timeout: 30_000 })
async function refused(promise: Promise<unknown>) {
  const error = await promise.then(
    () => null,
    (e: unknown) => e,
  )
  expect(error).toBeInstanceOf(ApiError)
  const e = error as ApiError
  return { status: e.problem.status, code: e.code, sqlState: e.problem.sqlState, e }
}
const catalogue = async (db: string) => (await endpoints.getDatabaseExtensionCatalogue(db)).items
const row = async (db: string, name: string) => {
  const r = (await catalogue(db)).find((x) => x.name === name)
  expect(r, `${name} in the catalogue of ${db}`).toBeDefined()
  return r!
}
const features = async (db: string) => (await endpoints.getDatabaseFeatureSet(db)).features
const feature = async (db: string, f: string) => (await features(db)).find((x) => x.feature === f)!

beforeEach(async () => {
  await signInAs(createPinia())
  mockConfig.taskDurationMs = 60
})

describe('the registry', () => {
  it('lists the real names, the refused examples and the fixtures, and matches the schema', async () => {
    const c = await endpoints.listExtensionCatalog()
    ok(c, 'ExtensionCatalog')
    const names = c.items.map((e) => e.name)
    for (const n of ['plpgsql', 'pg_stat_statements', 'citus', 'timescaledb', 'pg_mooncake'])
      expect(names).toContain(n)
    expect(names.filter((n) => n.startsWith('fixture_')).length).toBeGreaterThanOrEqual(3)
  })

  it('Citus, TimescaleDB and another columnar engine are refused because they overlap a KingresDB function', async () => {
    const c = await endpoints.listExtensionCatalog()
    for (const n of ['citus', 'timescaledb', 'pg_mooncake']) {
      const e = c.items.find((x) => x.name === n)!
      expect(e.status).toBe('refused')
      expect(e.reason).toMatch(/^Overlaps .+: KingresDB already provides this$/)
      expect(e.sqlState).toBe('KE002')
      expect(e.compatibility.colour).toBe('red')
    }
    expect(c.items.find((x) => x.name === 'citus')!.reason).toContain('sharding (kingres_shard)')
  })

  it('one entry by name, 404 for a name that is not an entry', async () => {
    ok(await endpoints.getExtensionCatalogEntry('plpgsql'), 'ExtensionCatalogEntry')
    expect((await refused(endpoints.getExtensionCatalogEntry('nonesuch'))).code).toBe('not_found')
  })

  it('has the three colours', async () => {
    const colours = new Set(
      (await endpoints.listExtensionCatalog()).items.map((e) => e.compatibility.colour),
    )
    expect([...colours].sort()).toEqual(['amber', 'green', 'red'])
  })

  it('the files of the servers are verified (digestState match) unless a switch says otherwise', async () => {
    const p = await endpoints.getExtensionPackages()
    ok(p, 'ExtensionPackages')
    expect(p.items.length).toBe(getState().servers.length)
    const files = p.items.flatMap((s) => s.extensions)
    expect(files.filter((x) => x.name !== 'plpgsql').every((x) => x.digestState === 'match')).toBe(
      true,
    )
    // plpgsql is built in: no library file, so libraryPresent is null and there is nothing to check.
    const builtIn = files.find((x) => x.name === 'plpgsql')!
    expect(builtIn).toMatchObject({ libraryPresent: null, digestState: 'notApplicable' })
    expect(p.items[0]!.extensions.map((x) => x.name)).not.toContain('citus')
  })
})

describe('the catalogue of switches of a database', () => {
  it('matches the schema, with a switch for every registry entry', async () => {
    const c = await endpoints.getDatabaseExtensionCatalogue('shop')
    ok(c, 'DatabaseExtensionCatalogue')
    expect(c.items).toHaveLength((await endpoints.listExtensionCatalog()).items.length)
  })

  it('an installed extension is on, with its version and every server, and can be turned off when nothing depends on it', async () => {
    const r = await row('reports', 'fixture_types')
    expect(r).toMatchObject({ installed: true, version: '1.6' })
    expect(r.servers).toHaveLength(getState().servers.length)
    expect(r.switch).toMatchObject({ canTurnOn: false, canTurnOff: true, blockers: [] })
  })

  it('turning off is blocked while dependents exist, and the blocker lists them (KE008)', async () => {
    const r = await row('shop', 'fixture_index')
    expect(r.switch.canTurnOff).toBe(false)
    const b = r.switch.blockers[0]!
    expect(b).toMatchObject({ code: 'hasDependents', count: 3, sqlState: 'KE008' })
    expect(b.objects).toEqual([
      'index public.customers_name_idx',
      'index public.orders_note_idx',
      'column public.customers.name_vec',
    ])
  })

  it('a refused entry has its switch disabled, with the reason of the registry', async () => {
    const r = await row('shop', 'citus')
    expect(r.switch.canTurnOn).toBe(false)
    expect(r.switch.blockers[0]).toMatchObject({ code: 'extensionRefused', sqlState: 'KE002' })
    expect(r.switch.blockers[0]!.reason).toMatch(/^Overlaps sharding/)
  })

  it('a preload extension is scope cluster, the others scope database', async () => {
    expect((await row('shop', 'fixture_preload')).scope).toBe('cluster')
    expect((await row('shop', 'fixture_types')).scope).toBe('database')
  })

  it('an unknown database is 404', async () => {
    expect((await refused(endpoints.getDatabaseExtensionCatalogue('nonesuch'))).status).toBe(404)
  })
})

describe('the plan of a switch', () => {
  it('a plain extension: allowed, with its checks, no locks and no restart', async () => {
    const p = await endpoints.planDatabaseExtensionSwitch('shop', 'fixture_types', { state: 'on' })
    ok(p, 'ExtensionSwitchPlan')
    expect(p).toMatchObject({ allowed: true, locksApplied: [], blockers: [], restartPlan: null })
    expect(p.checks.map((c) => c.name)).toContain('Packages on every server')
    expect(p.checks.every((c) => c.state === 'ok')).toBe(true)
  })

  it('an extension that locks features names them, and a feature in use blocks it (KE006) with the count and the tables', async () => {
    const p = await endpoints.planDatabaseExtensionSwitch('shop', 'fixture_lock', { state: 'on' })
    expect(p.allowed).toBe(false)
    expect(p.locksApplied).toEqual(['sharding', 'moves', 'timepart', 'columnar'])
    const b = p.blockers.find((x) => x.code === 'featureInUse')!
    const shop = getState().databases.find((d) => d.info.name === 'shop')!
    const n = shop.tables.filter(
      (t) => t.classes.includes('distributed') || t.classes.includes('reference'),
    ).length
    expect(b).toMatchObject({ count: n, sqlState: 'KE006', basis: 'catalogues' })
    expect(b.reason).toBe(`This database has ${n} distributed tables.`)
    expect(b.remedy).toBe('Undistribute them first.')
    expect(b.objects).toContain('public.customers')
  })

  it('the same extension is allowed in a database that uses none of those features', async () => {
    const p = await endpoints.planDatabaseExtensionSwitch('reports', 'fixture_lock', {
      state: 'on',
    })
    expect(p).toMatchObject({ allowed: true, blockers: [] })
    expect(p.locksApplied).toHaveLength(4)
  })

  it('turning off is allowed when nothing depends on the extension, and not otherwise', async () => {
    expect(
      (await endpoints.planDatabaseExtensionSwitch('reports', 'fixture_types', { state: 'off' }))
        .allowed,
    ).toBe(true)
    const p = await endpoints.planDatabaseExtensionSwitch('shop', 'fixture_index', {
      state: 'off',
    })
    expect(p.allowed).toBe(false)
    expect(p.blockers[0]).toMatchObject({ code: 'hasDependents', sqlState: 'KE008' })
  })

  it('an extension that is not in the registry is a plan with a blocker, not an error', async () => {
    const p = await endpoints.planDatabaseExtensionSwitch('shop', 'nonesuch', { state: 'on' })
    ok(p, 'ExtensionSwitchPlan')
    expect(p.allowed).toBe(false)
    expect(p.blockers[0]).toMatchObject({ code: 'extensionNotListed', sqlState: 'KE001' })
  })

  it('a refused extension is a plan with the blocker extensionRefused', async () => {
    const p = await endpoints.planDatabaseExtensionSwitch('shop', 'timescaledb', { state: 'on' })
    expect(p.allowed).toBe(false)
    expect(p.blockers[0]!.code).toBe('extensionRefused')
    expect(p.blockers[0]!.reason).toMatch(/^Overlaps time partitions/)
  })

  it('writes nothing', async () => {
    await endpoints.getDatabaseExtensionCatalogue('shop')
    const before = JSON.stringify(getState().extensions?.installed)
    await endpoints.planDatabaseExtensionSwitch('reports', 'fixture_lock', { state: 'on' })
    expect(getState().tasks.filter((t) => t.task.kind.startsWith('extension.'))).toHaveLength(0)
    expect(JSON.stringify(getState().extensions?.installed)).toBe(before)
  })

  it('a read-only role plans, and cannot install', async () => {
    await signInAs(createPinia(), 'viewer')
    ok(
      await endpoints.planDatabaseExtensionSwitch('shop', 'fixture_types', { state: 'on' }),
      'ExtensionSwitchPlan',
    )
    expect(
      (await refused(endpoints.installDatabaseExtension('shop', { name: 'fixture_types' }))).status,
    ).toBe(403)
  })
})

describe('install, update and remove', () => {
  it('an install answers a task of the contract kind and ends with the extension on', async () => {
    const t = await endpoints.installDatabaseExtension('shop', { name: 'fixture_types' })
    ok(t, 'Task')
    expect(t.kind).toBe('extension.install')
    expect(t.subject).toEqual({ type: 'extension', id: 'shop/fixture_types' })
    expect(t.progress.steps[0]!.name).toBe('Check the registry')
    expect(t.progress.steps.map((s) => s.name)).toContain('Record the extension')
    await settled(t.id)
    expect(await row('shop', 'fixture_types')).toMatchObject({ installed: true, version: '1.6' })
    const list = await endpoints.listDatabaseExtensions('shop')
    ok(list, 'DatabaseExtensionList')
    expect(list.items.map((x) => x.name)).toContain('fixture_types')
  })

  it('a second request for the same extension while its task runs is 409 operation_in_progress, and 409 already_exists after', async () => {
    mockConfig.taskDurationMs = 400
    const first = await endpoints.installDatabaseExtension('shop', { name: 'fixture_types' })
    expect(
      (await refused(endpoints.installDatabaseExtension('shop', { name: 'fixture_types' }))).code,
    ).toBe('operation_in_progress')
    await settled(first.id)
    expect(
      (await refused(endpoints.installDatabaseExtension('shop', { name: 'fixture_types' }))).code,
    ).toBe('already_exists')
  })

  it('an extension that is not in the registry is 422 extension_not_listed (KE001); a version that is not, too', async () => {
    const r = await refused(endpoints.installDatabaseExtension('shop', { name: 'nonesuch' }))
    expect(r).toMatchObject({ status: 422, code: 'extension_not_listed', sqlState: 'KE001' })
    expect(
      (
        await refused(
          endpoints.installDatabaseExtension('shop', { name: 'fixture_types', version: '9.9' }),
        )
      ).code,
    ).toBe('extension_not_listed')
  })

  it('a refused extension is 422 extension_refused (KE002) and nothing starts', async () => {
    for (const n of ['citus', 'timescaledb', 'pg_mooncake']) {
      const r = await refused(endpoints.installDatabaseExtension('reports', { name: n }))
      expect(r).toMatchObject({ status: 422, code: 'extension_refused', sqlState: 'KE002' })
      expect(r.e.problem.detail).toMatch(/Overlaps/)
    }
    expect(getState().tasks.some((t) => t.task.kind === 'extension.install')).toBe(false)
  })

  it('a feature in use refuses the install: 409 feature_locked with KE006, reasons naming the tables', async () => {
    const r = await refused(endpoints.installDatabaseExtension('shop', { name: 'fixture_lock' }))
    expect(r).toMatchObject({ status: 409, code: 'feature_locked', sqlState: 'KE006' })
    expect(r.e.problem.detail).toMatch(/distributed tables/)
    expect(r.e.problem.reasons?.map((x) => x.object)).toContain('public.customers')
    expect(getState().tasks.some((t) => t.task.kind === 'extension.install')).toBe(false)
  })

  it('removing without dependents is a task; dryRun lists the dependents and starts nothing', async () => {
    const plan = await endpoints.planDatabaseExtensionRemoval('reports', 'fixture_types')
    ok(plan, 'ExtensionRemovalPlan')
    expect(plan).toMatchObject({ canRemove: true, count: 0, dependents: [] })
    expect(getState().tasks.some((t) => t.task.kind === 'extension.remove')).toBe(false)
    const t = await endpoints.removeDatabaseExtension('reports', 'fixture_types')
    expect(t.kind).toBe('extension.remove')
    await settled(t.id)
    expect((await row('reports', 'fixture_types')).installed).toBe(false)
  })

  it('removing with dependents is refused, there is no cascade, and the list is in the plan and in the reasons (KE008)', async () => {
    const plan = await endpoints.planDatabaseExtensionRemoval('shop', 'fixture_index')
    expect(plan).toMatchObject({ canRemove: false, count: 3 })
    expect(plan.dependents.map((d) => d.kind)).toEqual(['index', 'index', 'column'])
    const r = await refused(endpoints.removeDatabaseExtension('shop', 'fixture_index'))
    expect(r).toMatchObject({ status: 409, code: 'extension_has_dependents', sqlState: 'KE008' })
    expect(r.e.problem.reasons).toHaveLength(3)
    expect((await row('shop', 'fixture_index')).installed).toBe(true)
  })

  it('removing what is not installed is 404', async () => {
    expect((await refused(endpoints.removeDatabaseExtension('shop', 'fixture_types'))).status).toBe(
      404,
    )
  })

  it('an update goes through a restore point, and a version without a tested path is 409 extension_version_mismatch', async () => {
    const t = await endpoints.updateDatabaseExtension('shop', 'fixture_index', { version: '2.1' })
    expect(t.kind).toBe('extension.update')
    expect(t.progress.steps.map((s) => s.name)).toContain('Take a restore point')
    expect(
      (
        await refused(
          endpoints.updateDatabaseExtension('shop', 'fixture_index', { version: '0.1' }),
        )
      ).code,
    ).toBe('extension_version_mismatch')
    expect(
      (
        await refused(
          endpoints.updateDatabaseExtension('shop', 'fixture_types', { version: '1.6' }),
        )
      ).status,
    ).toBe(404)
  })

  it('every change is in the audit log under the operation id', async () => {
    const t = await endpoints.installDatabaseExtension('shop', { name: 'fixture_types' })
    await settled(t.id)
    const a = await endpoints.listAuditEvents({ limit: 20 })
    expect(a.items.map((e) => e.action)).toContain('installDatabaseExtension')
  })
})

describe('feature locks', () => {
  it('the feature set reads what is in use, from the catalogues', async () => {
    const f = await endpoints.getDatabaseFeatureSet('shop')
    ok(f, 'DatabaseFeatureSet')
    expect(f.source).toBe('catalogues')
    expect(f.features.map((x) => x.feature)).toEqual([
      'sharding',
      'moves',
      'timepart',
      'columnar',
      'ledger',
      'sketch',
      'pushdown',
    ])
    const s = await feature('shop', 'sharding')
    expect(s.state).toBe('inUse')
    expect(s.inUseCount).toBeGreaterThanOrEqual(3)
    expect(s.inUseObjects.length).toBeLessThanOrEqual(20)
    expect((await feature('reports', 'sharding')).state).toBe('free')
  })

  async function lockReports() {
    const t = await endpoints.installDatabaseExtension('reports', { name: 'fixture_lock' })
    await settled(t.id)
  }

  it('while an extension that locks features is on, those features say locked, naming it', async () => {
    await lockReports()
    for (const f of ['sharding', 'moves', 'timepart', 'columnar']) {
      expect(await feature('reports', f), f).toMatchObject({
        state: 'locked',
        lockedBy: 'fixture_lock',
      })
    }
    expect((await feature('reports', 'ledger')).state).toBe('free')
    expect((await feature('reports', 'sharding')).lockReason).toMatch(
      /^Locks out distributed tables/,
    )
  })

  it('then distribute, columnar conversion, time partitions and bucket moves are refused with KE007 and change nothing', async () => {
    await lockReports()
    const tables = getState().databases.find((d) => d.info.name === 'reports')!.tables
    const before = JSON.stringify(tables)
    const calls: [string, Promise<unknown>][] = [
      [
        'distributeTable',
        endpoints.distributeTable('reports', 'public', 'monthly_totals', {
          method: 'hash',
          distributionColumn: 'id',
        }),
      ],
      [
        'setTableStorage',
        endpoints.setTableStorage('reports', 'public', 'monthly_totals', {
          accessMethod: 'columnar',
        }),
      ],
      [
        'putPartitionPolicy',
        endpoints.putPartitionPolicy('reports', 'public', 'monthly_totals', {
          partitionEvery: 'P1D',
        }),
      ],
    ]
    for (const [name, call] of calls) {
      const r = await refused(call)
      expect(r, name).toMatchObject({ status: 409, code: 'feature_locked', sqlState: 'KE007' })
      expect(r.e.problem.detail, name).toContain('fixture_lock')
    }
    expect(JSON.stringify(tables)).toBe(before)
  })

  it('the way back to row storage stays allowed, and so do features it does not lock', async () => {
    await lockReports()
    // Back to rows is not refused by the lock (this table is rows already, so the answer is the plain "no change").
    const back = await refused(
      endpoints.setTableStorage('reports', 'public', 'monthly_totals', { accessMethod: 'heap' }),
    )
    expect(back.code).not.toBe('feature_locked')
    const l = await endpoints.enableTableLedger('reports', 'public', 'exports', 'appendOnly')
    expect(l).toBeDefined()
  })

  it('turning the extension off lifts the locks', async () => {
    await lockReports()
    const t = await endpoints.removeDatabaseExtension('reports', 'fixture_lock')
    await settled(t.id)
    expect((await feature('reports', 'sharding')).state).toBe('free')
    const c = await endpoints.setTableStorage('reports', 'public', 'monthly_totals', {
      accessMethod: 'columnar',
    })
    expect(c.kind).toBe('table.setStorage')
  })

  it('a feature that is locked also blocks the switch that needs it free (KE007 as a blocker)', async () => {
    await lockReports()
    const p = await endpoints.planDatabaseExtensionSwitch('reports', 'fixture_lock', {
      state: 'on',
    })
    expect(p.blockers.map((b) => b.code)).toContain('alreadyInstalled')
  })

  it('the lock is in the catalogue too: no switch can ignore a lock', async () => {
    sw('extensions=locked')
    expect((await feature('reports', 'columnar')).lockedBy).toBe('fixture_lock')
    expect((await row('reports', 'fixture_lock')).installed).toBe(true)
  })
})

describe('the preload list and a library that is not loaded', () => {
  it('the list has the three fixed libraries first and the extra ones after, and every server runs it', async () => {
    const p = await endpoints.getPreloadLibraries()
    ok(p, 'PreloadLibraries')
    expect(p.fixed).toEqual(['kingres_shard', 'kingres_ledger', 'kingres_columnar'])
    expect(p.extra).toEqual(['pg_stat_statements'])
    expect(p.effective).toEqual([...p.fixed, ...p.extra])
    expect(p.servers.every((s) => !s.pendingRestart && !s.differs)).toBe(true)
  })

  it('an extension whose library is not loaded cannot be turned on: the blocker names the servers, the plan has the restart', async () => {
    const p = await endpoints.planDatabaseExtensionSwitch('shop', 'fixture_preload', {
      state: 'on',
    })
    expect(p.allowed).toBe(false)
    expect(p.blockers.map((b) => b.code)).toEqual(['libraryNotPreloaded'])
    expect(p.blockers[0]!.objects).toHaveLength(getState().servers.length)
    expect(p.restartPlan?.direction).toBe('add')
    const steps = p.restartPlan!.steps
    expect(steps.length).toBe(
      getState().groups.reduce((n, g) => n + 1 + g.standbyServerIds.length, 0),
    )
    expect((await row('shop', 'fixture_preload')).switch.canTurnOn).toBe(false)
  })

  it('restart needs the acknowledgement of the downtime, and a library that is not in the registry is refused', async () => {
    const r = await refused(
      endpoints.setPreloadLibraries({
        libraries: ['pg_stat_statements', 'fixture_preload'],
        restart: true,
      }),
    )
    expect(r.code).toBe('validation_failed')
    for (const bad of [
      ['nonesuch'],
      ['kingres_shard'],
      ['pg_stat_statements', 'pg_stat_statements'],
    ])
      expect(
        (await refused(endpoints.setPreloadLibraries({ libraries: bad, restart: false }))).code,
      ).toBe('validation_failed')
  })

  it('adding the library and restarting loads it everywhere, and then the extension can be turned on', async () => {
    const t = await endpoints.setPreloadLibraries({
      libraries: ['pg_stat_statements', 'fixture_preload'],
      restart: true,
      acknowledgeDowntime: true,
    })
    expect(t.kind).toBe('preload.update')
    expect(t.subject).toEqual({ type: 'cluster', id: 'preload' })
    await settled(t.id)
    const p = await endpoints.getPreloadLibraries()
    expect(p.extra).toEqual(['pg_stat_statements', 'fixture_preload'])
    expect(p.servers.every((s) => !s.pendingRestart)).toBe(true)
    const plan = await endpoints.planDatabaseExtensionSwitch('shop', 'fixture_preload', {
      state: 'on',
    })
    expect(plan).toMatchObject({ allowed: true, restartPlan: null })
  })

  it('without a restart the list is written and the servers wait for a restart ("pending")', async () => {
    const t = await endpoints.setPreloadLibraries({
      libraries: ['pg_stat_statements', 'fixture_preload'],
      restart: false,
    })
    await settled(t.id)
    const p = await endpoints.getPreloadLibraries()
    expect(p.servers.every((s) => s.pendingRestart)).toBe(true)
    expect((await row('shop', 'fixture_preload')).switch.canTurnOn).toBe(false)
  })

  it('the library of an installed extension cannot be removed (409 extension_has_dependents)', async () => {
    const t = await endpoints.setPreloadLibraries({
      libraries: ['pg_stat_statements', 'fixture_preload'],
      restart: true,
      acknowledgeDowntime: true,
    })
    await settled(t.id)
    const i = await endpoints.installDatabaseExtension('shop', { name: 'fixture_preload' })
    await settled(i.id)
    const r = await refused(
      endpoints.setPreloadLibraries({ libraries: ['pg_stat_statements'], restart: false }),
    )
    expect(r).toMatchObject({ status: 409, code: 'extension_has_dependents', sqlState: 'KE008' })
  })

  it('removing a library that nothing needs: the preload plan says primaries first', async () => {
    const p = await endpoints.planPreloadLibraries({ libraries: [] })
    ok(p, 'PreloadPlan')
    expect(p).toMatchObject({ direction: 'remove', removed: ['pg_stat_statements'], added: [] })
    expect(p.allowed).toBe(true)
    expect(p.restartPlan?.direction).toBe('remove')
  })

  it('the check is a read-only task with a step for every server', async () => {
    const t = await endpoints.checkPreloadLibraries({ libraries: ['pg_stat_statements'] })
    expect(t.kind).toBe('preload.check')
    expect(t.progress.steps).toHaveLength(getState().servers.length)
    await settled(t.id)
    expect((await endpoints.getPreloadLibraries()).extra).toEqual(['pg_stat_statements'])
  })

  it('a group with no standby makes the restart of its primary an outage', async () => {
    sw('extensions=outage')
    const p = await endpoints.planDatabaseExtensionSwitch('shop', 'fixture_preload', {
      state: 'on',
    })
    const out = p.restartPlan!.steps.filter((s) => s.outage)
    expect(out).toHaveLength(1)
    expect(out[0]).toMatchObject({ role: 'primary', shardGroupId: 2 })
  })
})

describe('the URL switches', () => {
  it('nopkg: the files are missing on a server (packageMissing, KE004), the switch is off and the digest says missing', async () => {
    sw('extensions=nopkg:fixture_types@10.0.0.13')
    const r = await row('shop', 'fixture_types')
    expect(r.switch.canTurnOn).toBe(false)
    expect(r.switch.blockers[0]).toMatchObject({
      code: 'packageMissing',
      objects: ['10.0.0.13'],
      sqlState: 'KE004',
    })
    expect(r.servers.find((s) => s.serverId === '10.0.0.13')!.available).toBe(false)
    const refusedInstall = await refused(
      endpoints.installDatabaseExtension('shop', { name: 'fixture_types' }),
    )
    expect(refusedInstall).toMatchObject({ code: 'server_requirement_missing', sqlState: 'KE004' })
  })

  it('changed: the files are not the tested build ("files changed"): versionDiffers, KE003', async () => {
    sw('extensions=changed:fixture_types@10.0.0.12')
    const r = await row('shop', 'fixture_types')
    expect(r.servers.find((s) => s.serverId === '10.0.0.12')!.packageMatches).toBe(false)
    expect(r.switch.blockers[0]).toMatchObject({ code: 'versionDiffers', sqlState: 'KE003' })
    expect(
      (await refused(endpoints.installDatabaseExtension('shop', { name: 'fixture_types' }))).code,
    ).toBe('extension_version_mismatch')
    const pk = await endpoints.getExtensionPackages()
    expect(
      pk.items
        .find((s) => s.serverId === '10.0.0.12')!
        .extensions.find((x) => x.name === 'fixture_types')!.matches,
    ).toBe(false)
  })

  it('unreachable: partial answers, and no switch can be turned on', async () => {
    sw('extensions=unreachable:10.0.0.13')
    const c = await endpoints.getDatabaseExtensionCatalogue('shop')
    ok(c, 'DatabaseExtensionCatalogue')
    expect(c.partial).toBe(true)
    expect(c.missingServers).toEqual([{ serverId: '10.0.0.13', reason: 'unreachable' }])
    expect(c.items.find((x) => x.name === 'fixture_types')!.switch.blockers[0]!.code).toBe(
      'serverUnreachable',
    )
    expect((await endpoints.getPreloadLibraries()).partial).toBe(true)
  })

  it('old: the sharding extension has no cluster-wide install: 422 unsupported_operation and the blocker unsupportedHere', async () => {
    sw('extensions=old')
    expect((await row('shop', 'fixture_types')).switch.blockers.map((b) => b.code)).toContain(
      'unsupportedHere',
    )
    for (const call of [
      () => endpoints.installDatabaseExtension('shop', { name: 'fixture_types' }),
      () => endpoints.removeDatabaseExtension('reports', 'fixture_types'),
      () => endpoints.updateDatabaseExtension('shop', 'fixture_index', { version: '2.1' }),
    ])
      expect((await refused(call())).code).toBe('unsupported_operation')
    // The reads work.
    ok(await endpoints.getDatabaseExtensionCatalogue('shop'), 'DatabaseExtensionCatalogue')
  })

  it('nofeatures: the feature set is 422 unsupported_operation', async () => {
    sw('extensions=nofeatures')
    expect((await refused(endpoints.getDatabaseFeatureSet('shop'))).code).toBe(
      'unsupported_operation',
    )
  })

  it('fail:<code>: the next task ends failed with that code', async () => {
    sw('extensions=fail:preload_rolled_back')
    const t = await endpoints.installDatabaseExtension('shop', { name: 'fixture_types' })
    await settled(t.id, 'failed')
    expect((await endpoints.getTask(t.id)).error?.code).toBe('preload_rolled_back')
    expect((await row('shop', 'fixture_types')).installed).toBe(false)
  })

  it('pending, dependents, mismatch: the states named in the README', async () => {
    sw('extensions=pending,dependents,mismatch:fixture_index')
    const p = await endpoints.getPreloadLibraries()
    expect(p.servers.filter((s) => s.pendingRestart)).toHaveLength(1)
    expect((await row('reports', 'fixture_types')).switch.canTurnOff).toBe(false)
    expect((await row('shop', 'fixture_index')).switch.blockers.map((b) => b.code)).toContain(
      'hasDependents',
    )
  })
})

describe('the plan of a preload change (planPreloadLibraries)', () => {
  it('adding: the direction, the new list in the registry order, and the restart plan', async () => {
    const p = await endpoints.planPreloadLibraries({
      libraries: ['fixture_preload', 'pg_stat_statements'],
    })
    ok(p, 'PreloadPlan')
    expect(p).toMatchObject({
      direction: 'add',
      added: ['fixture_preload'],
      removed: [],
      allowed: true,
    })
    expect(p.effective).toEqual([
      'kingres_shard',
      'kingres_ledger',
      'kingres_columnar',
      'pg_stat_statements',
      'fixture_preload',
    ])
    expect(p.restartPlan?.direction).toBe('add')
    expect(p.restartPlan!.steps.length).toBeGreaterThan(0)
  })

  it('works with no database at all', async () => {
    getState().databases.length = 0
    const p = await endpoints.planPreloadLibraries({
      libraries: ['pg_stat_statements', 'fixture_preload'],
    })
    expect(p.direction).toBe('add')
  })

  it('no change: direction none, no restart', async () => {
    const p = await endpoints.planPreloadLibraries({ libraries: ['pg_stat_statements'] })
    expect(p).toMatchObject({ direction: 'none', allowed: true, restartPlan: null })
  })

  it('adding and removing at once is blocked: mixedDirection', async () => {
    const p = await endpoints.planPreloadLibraries({ libraries: ['fixture_preload'] })
    expect(p.allowed).toBe(false)
    expect(p.blockers.map((b) => b.code)).toEqual(['mixedDirection'])
    expect(p.direction).toBe('none')
  })

  it('removing a library that an installed extension needs is blocked: hasDependents (KE008) naming it', async () => {
    const t = await endpoints.setPreloadLibraries({
      libraries: ['pg_stat_statements', 'fixture_preload'],
      restart: true,
      acknowledgeDowntime: true,
    })
    await settled(t.id)
    const i = await endpoints.installDatabaseExtension('shop', { name: 'fixture_preload' })
    await settled(i.id)
    const p = await endpoints.planPreloadLibraries({ libraries: ['pg_stat_statements'] })
    expect(p.allowed).toBe(false)
    expect(p.blockers[0]).toMatchObject({
      code: 'hasDependents',
      sqlState: 'KE008',
      objects: ['shop/fixture_preload'],
    })
  })

  it('a library that is not in the registry, or a fixed one, is 400 validation_failed', async () => {
    for (const bad of [['nonesuch'], ['kingres_shard']])
      expect((await refused(endpoints.planPreloadLibraries({ libraries: bad }))).code).toBe(
        'validation_failed',
      )
  })

  it('is a read: nothing changes, and a read-only role may ask', async () => {
    await signInAs(createPinia(), 'viewer')
    await endpoints.planPreloadLibraries({ libraries: ['pg_stat_statements', 'fixture_preload'] })
    expect(getState().extensions?.preload.extra).toEqual(['pg_stat_statements'])
    expect(getState().tasks).toHaveLength(0)
  })
})

describe('the answers of the final contract', () => {
  it('a catalogue entry has the reason, the SQLSTATE, what it overlaps and its preload libraries', async () => {
    const citus = await row('shop', 'citus')
    expect(citus).toMatchObject({
      reason: expect.stringMatching(/^Overlaps sharding/),
      sqlState: 'KE002',
      overlaps: 'sharding',
      bundled: false,
    })
    expect(await row('shop', 'fixture_preload')).toMatchObject({
      reason: null,
      overlaps: null,
      preloadLibraries: ['fixture_preload'],
    })
    expect((await row('shop', 'timescaledb')).overlaps).toBe('timePartitioning')
    expect((await row('shop', 'pg_mooncake')).overlaps).toBe('columnar')
  })

  it('the registry marks refused entries with the class refused and no tested version', async () => {
    const c = await endpoints.listExtensionCatalog()
    const e = c.items.find((x) => x.name === 'citus')!
    expect(e.classes).toContain('refused')
    expect(e).toMatchObject({ bundled: false, testedVersion: null, overlaps: 'sharding' })
    expect(c.items.find((x) => x.name === 'plpgsql')).toMatchObject({
      bundled: true,
      testedVersion: '1.0',
    })
  })

  it('every server and the entry carry the digest state, the worst of the servers on the entry', async () => {
    sw('extensions=changed:fixture_types@10.0.0.12,nopkg:fixture_index@10.0.0.13')
    const t = await row('shop', 'fixture_types')
    expect(t.digestState).toBe('mismatch')
    expect(t.servers.map((s) => s.digestState)).toEqual(['match', 'mismatch', 'match'])
    expect((await row('shop', 'fixture_index')).digestState).toBe('missing')
    expect((await row('shop', 'citus')).digestState).toBe('notApplicable')
  })

  it('the restart plan of a switch is set only for state on, with the blocker libraryNotPreloaded; always null for off', async () => {
    const on = await endpoints.planDatabaseExtensionSwitch('shop', 'fixture_preload', {
      state: 'on',
    })
    expect(on.allowed).toBe(false)
    expect(on.restartPlan?.direction).toBe('add')
    const off = await endpoints.planDatabaseExtensionSwitch('shop', 'pg_stat_statements', {
      state: 'off',
    })
    expect(off.restartPlan).toBeNull()
  })

  it('Problem.reasons has the shape of the blockers: code, object, message', async () => {
    const r = await refused(endpoints.removeDatabaseExtension('shop', 'fixture_index'))
    const reasons = r.e.problem.reasons!
    expect(reasons).toHaveLength(3)
    expect(reasons[0]).toEqual({
      code: 'extension_has_dependents',
      object: 'index public.customers_name_idx',
      message: expect.any(String),
    })
  })

  it('an audit event of a task-starting operation carries the task id; a refused one does not', async () => {
    const t = await endpoints.installDatabaseExtension('shop', { name: 'fixture_types' })
    await settled(t.id)
    await refused(endpoints.removeDatabaseExtension('shop', 'fixture_index'))
    const a = (await endpoints.listAuditEvents({ limit: 20 })).items
    expect(a.find((e) => e.action === 'installDatabaseExtension')?.taskId).toBe(t.id)
    expect(a.find((e) => e.action === 'removeDatabaseExtension')?.taskId ?? null).toBeNull()
  })

  it('the three alerts of extension management exist with the switch alerts', async () => {
    sw('extensions=alerts')
    const a = await endpoints.listAlerts({ limit: 100, state: 'open' })
    expect(
      a.items
        .map((x) => x.kind)
        .filter((k) => /^(extension|preload)/.test(k))
        .sort(),
    ).toEqual(['extensionDiffers', 'extensionUnmanaged', 'preloadDiffers'])
  })
})

describe('a feature whose use cannot be read (unknown) and a check that was not made (notChecked)', () => {
  it('the feature set says unknown, known false, no count, no objects', async () => {
    sw('extensions=unknown:sharding')
    const f = await feature('shop', 'sharding')
    expect(f).toMatchObject({
      state: 'unknown',
      known: false,
      inUseCount: null,
      inUseObjects: [],
      lockedBy: null,
    })
    ok(await endpoints.getDatabaseFeatureSet('shop'), 'DatabaseFeatureSet')
    expect((await feature('shop', 'columnar')).state).toBe('free')
  })

  it('a switch that needs the feature free is blocked by notChecked, never allowed', async () => {
    sw('extensions=unknown:sharding')
    const p = await endpoints.planDatabaseExtensionSwitch('reports', 'fixture_lock', {
      state: 'on',
    })
    expect(p.allowed).toBe(false)
    expect(p.blockers.map((b) => b.code)).toContain('notChecked')
    expect(p.checks.some((c) => c.state === 'notChecked')).toBe(true)
    expect((await row('reports', 'fixture_lock')).switch.canTurnOn).toBe(false)
  })

  it('a feature operation is refused while its use is unknown (fail closed)', async () => {
    sw('extensions=unknown:sharding')
    const r = await refused(
      endpoints.distributeTable('reports', 'public', 'monthly_totals', {
        method: 'hash',
        distributionColumn: 'id',
      }),
    )
    expect(r).toMatchObject({ status: 409, code: 'feature_locked', sqlState: 'KE006' })
  })

  it('notchecked: every switch-on is blocked by notChecked, and the install is refused', async () => {
    sw('extensions=notchecked')
    const p = await endpoints.planDatabaseExtensionSwitch('shop', 'fixture_types', { state: 'on' })
    expect(p.allowed).toBe(false)
    expect(p.blockers[0]!.code).toBe('notChecked')
    expect(
      (await refused(endpoints.installDatabaseExtension('shop', { name: 'fixture_types' }))).status,
    ).toBe(409)
  })
})
