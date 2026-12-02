// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The rules of the extension console (contract 0.35.0), without a page: which feature is locked by which extension and the words
// for it, when a switch can be used and why not, when a plan needs a confirmation, the order of a restart, and the state of the
// files. The mutants of scripts/mutants-extensions.mjs change this module and expect these tests (and the page tests) to fail.
import { describe, expect, it } from 'vitest'
import {
  actionLockText,
  actionUnknownText,
  countByKind,
  featureUnknown,
  isNotChecked,
  unknownFeatures,
  unknownText,
  entryDigest,
  worstDigest,
  featureLock,
  featureLocks,
  hasNewerTested,
  lackingServers,
  lockText,
  needsConfirmation,
  onEveryServer,
  orderRestartSteps,
  outageSteps,
  restartOrderText,
  switchView,
} from '@/lib/extensions'
import type {
  DatabaseExtensionCatalogueEntry,
  DatabaseFeatureSet,
  ExtensionSwitchPlan,
  PreloadRestartPlan,
  PreloadRestartStep,
  SwitchBlocker,
} from '@/api/types'

const feature = (
  f: DatabaseFeatureSet['features'][number]['feature'],
  state: 'free' | 'inUse' | 'locked' | 'unknown',
  lockedBy: string | null = null,
  lockReason: string | null = null,
): DatabaseFeatureSet['features'][number] => ({
  feature: f,
  state,
  known: true,
  inUseCount: state === 'inUse' ? 3 : 0,
  inUseObjects: [],
  lockedBy,
  lockReason,
  basis: 'catalogues',
})
const set = (...features: DatabaseFeatureSet['features']): DatabaseFeatureSet => ({
  databaseName: 'reports',
  source: 'catalogues',
  features,
})

describe('feature locks', () => {
  const s = set(
    feature('sharding', 'locked', 'fixture_lock', 'It cannot live next to distributed tables.'),
    feature('timepart', 'inUse'),
    // A feature in use is not locked, even if an extension is named (the state decides).
    feature('moves', 'inUse', 'fixture_lock', 'in use, not locked'),
    feature('columnar', 'free'),
    feature('ledger', 'locked', null, null),
  )

  it('a locked feature names the extension and the reason', () => {
    expect(featureLock(s, 'sharding')).toEqual({
      feature: 'sharding',
      extension: 'fixture_lock',
      reason: 'It cannot live next to distributed tables.',
    })
  })

  it('a feature in use or free is not locked, and neither is one with no extension named', () => {
    expect(featureLock(s, 'timepart')).toBeNull()
    expect(featureLock(s, 'columnar')).toBeNull()
    expect(featureLock(s, 'ledger')).toBeNull()
    expect(featureLock(s, 'moves')).toBeNull()
  })

  it('no feature set (an older server) locks nothing', () => {
    expect(featureLock(undefined, 'sharding')).toBeNull()
    expect(featureLocks(null)).toEqual([])
    expect(actionLockText(undefined, 'distributeTable')).toBe('')
  })

  it('lists the locks in the order of the answer', () => {
    expect(featureLocks(s).map((l) => l.feature)).toEqual(['sharding'])
  })

  it('the text names the extension, says what to do and ends the reason with a full stop', () => {
    const text = lockText(featureLock(s, 'sharding'))
    expect(text).toContain('Locked by fixture_lock in this database.')
    expect(text).toContain('It cannot live next to distributed tables.')
    expect(text).toContain('Switch fixture_lock off')
    expect(lockText(null)).toBe('')
  })

  it('an action is locked by the feature it needs, and by no other', () => {
    const only = (f: 'sharding' | 'moves' | 'timepart' | 'columnar' | 'ledger' | 'sketch') =>
      set(feature(f, 'locked', 'x', 'r'))
    const cases: [Parameters<typeof actionLockText>[1], string][] = [
      ['distributeTable', 'sharding'],
      ['distributeSchema', 'sharding'],
      ['moveSchema', 'moves'],
      ['splitBucket', 'moves'],
      ['enableTableLedger', 'ledger'],
      ['setTableStorage', 'columnar'],
      ['setPartitionStorage', 'columnar'],
      ['putPartitionPolicy', 'timepart'],
      ['configureApproximateAggregates', 'sketch'],
    ]
    for (const [action, f] of cases) {
      expect(actionLockText(only(f as 'sharding'), action), `${action} by ${f}`).toContain(
        'Locked by x',
      )
      const others = (['sharding', 'moves', 'timepart', 'columnar', 'ledger', 'sketch'] as const)
        .filter((o) => o !== f)
        .map((o) => actionLockText(only(o), action))
      expect(others, `${action} is free of the other features`).toEqual(others.map(() => ''))
    }
  })
})

const blocker = (code: string, objects: string[] = []): SwitchBlocker => ({
  code,
  reason: `reason of ${code}`,
  remedy: `remedy of ${code}`,
  count: objects.length,
  objects,
})
const entry = (
  over: Partial<DatabaseExtensionCatalogueEntry> & {
    sw?: Partial<DatabaseExtensionCatalogueEntry['switch']>
  } = {},
): DatabaseExtensionCatalogueEntry => {
  const { sw, ...rest } = over
  return {
    name: 'fixture_types',
    summary: 's',
    description: 'd',
    extensionConflicts: [],
    status: 'supported',
    reason: null,
    sqlState: null,
    overlaps: null,
    preloadLibraries: [],
    bundled: true,
    digestState: 'match',
    installed: false,
    version: null,
    targetVersion: '1.6',
    servers: [
      {
        serverId: 'a',
        available: true,
        installedVersion: null,
        packageMatches: true,
        digestState: 'match',
      },
      {
        serverId: 'b',
        available: true,
        installedVersion: null,
        packageMatches: true,
        digestState: 'match',
      },
    ],
    compatibility: { colour: 'green', limits: [], conflicts: [] },
    scope: 'database',
    switch: { canTurnOn: true, canTurnOff: false, blockers: [], ...sw },
    ...rest,
  }
}

describe('the state of a switch', () => {
  it('an extension that is not installed can be turned on when the server says so', () => {
    expect(switchView(entry())).toMatchObject({ on: false, disabled: false, refused: false })
  })

  it('it cannot be turned on while a blocker stops it, and the blockers are given', () => {
    const v = switchView(entry({ sw: { canTurnOn: false, blockers: [blocker('featureInUse')] } }))
    expect(v.disabled).toBe(true)
    expect(v.blockers.map((b) => b.code)).toEqual(['featureInUse'])
  })

  it('an installed extension can be turned off only when nothing depends on it (no cascade)', () => {
    const base = { installed: true, version: '1.6' }
    expect(
      switchView(entry({ ...base, sw: { canTurnOn: false, canTurnOff: true } })).disabled,
    ).toBe(false)
    const v = switchView(
      entry({
        ...base,
        sw: {
          canTurnOn: true,
          canTurnOff: false,
          blockers: [blocker('hasDependents', ['index public.a'])],
        },
      }),
    )
    expect(v).toMatchObject({ on: true, disabled: true })
    expect(v.blockers[0]?.objects).toEqual(['index public.a'])
  })

  it('the direction decides which flag counts: an installed one ignores canTurnOn, a free one ignores canTurnOff', () => {
    expect(
      switchView(entry({ installed: true, sw: { canTurnOn: true, canTurnOff: false } })).disabled,
    ).toBe(true)
    expect(switchView(entry({ sw: { canTurnOn: false, canTurnOff: true } })).disabled).toBe(true)
  })

  it('a library that is not loaded yet keeps the switch usable (the plan adds the library first); other blockers with it do not', () => {
    const lib = switchView(
      entry({ sw: { canTurnOn: false, blockers: [blocker('libraryNotPreloaded', ['a'])] } }),
    )
    expect(lib).toMatchObject({ disabled: false, libraryStep: true })
    const both = switchView(
      entry({
        sw: {
          canTurnOn: false,
          blockers: [blocker('libraryNotPreloaded'), blocker('packageMissing', ['b'])],
        },
      }),
    )
    expect(both).toMatchObject({ disabled: true, libraryStep: false })
    // An installed extension is never "adding a library".
    expect(
      switchView(
        entry({
          installed: true,
          sw: { canTurnOff: false, blockers: [blocker('libraryNotPreloaded')] },
        }),
      ).libraryStep,
    ).toBe(false)
  })

  it('a refused entry shows a disabled switch with the reason of the registry', () => {
    const v = switchView(
      entry({
        status: 'refused',
        sw: { canTurnOn: false, blockers: [blocker('extensionRefused')] },
      }),
    )
    expect(v).toMatchObject({ refused: true, disabled: true })
    expect(v.blockers[0]?.code).toBe('extensionRefused')
  })

  it('a refused entry stays disabled even if the server wrongly says it can be turned on', () => {
    expect(switchView(entry({ status: 'refused' })).disabled).toBe(true)
  })

  it('a switch that is disabled without a blocker still says why', () => {
    const v = switchView(entry({ sw: { canTurnOn: false } }))
    expect(v.blockers).toHaveLength(1)
    expect(v.blockers[0]?.reason).toMatch(/not allow this extension to be turned on/i)
    const off = switchView(entry({ installed: true, sw: { canTurnOff: false } }))
    expect(off.blockers[0]?.reason).toMatch(/turned off/i)
  })
})

const plan = (over: Partial<ExtensionSwitchPlan> = {}): ExtensionSwitchPlan => ({
  extensionName: 'fixture_types',
  state: 'on',
  allowed: true,
  version: '1.6',
  checks: [],
  locksApplied: [],
  blockers: [],
  restartPlan: null,
  ...over,
})
const step = (
  serverId: string,
  role: 'primary' | 'standby',
  shardGroupId: number,
  instanceId: number,
  outage = false,
): PreloadRestartStep => ({ serverId, instanceId, role, shardGroupId, outage })

describe('when a plan needs a confirmation', () => {
  it('a plain turning on needs none', () => {
    expect(needsConfirmation(plan())).toBe(false)
    expect(needsConfirmation(plan({ restartPlan: { direction: 'none', steps: [] } }))).toBe(false)
  })

  it('turning off always does (the extension is dropped)', () => {
    expect(needsConfirmation(plan({ state: 'off' }))).toBe(true)
  })

  it('locks do', () => {
    expect(needsConfirmation(plan({ locksApplied: ['sharding'] }))).toBe(true)
  })

  it('a restart does, and a restart plan with no step does not', () => {
    expect(
      needsConfirmation(
        plan({ restartPlan: { direction: 'add', steps: [step('a', 'standby', 1, 1)] } }),
      ),
    ).toBe(true)
    expect(needsConfirmation(plan({ restartPlan: { direction: 'add', steps: [] } }))).toBe(false)
  })
})

describe('the order of a restart', () => {
  const steps: PreloadRestartStep[] = [
    step('a', 'primary', 0, 1),
    step('b', 'standby', 0, 2),
    step('a', 'primary', 1, 3),
    step('b', 'standby', 1, 4),
    step('b', 'primary', 2, 5, true),
    step('c', 'standby', 2, 6),
  ]
  const ids = (p: PreloadRestartPlan) => orderRestartSteps(p).map((s) => s.instanceId)

  it('adding: standbys first, then primaries, the map group (0) last', () => {
    // groups 1 and 2: standbys (4, 6), then primaries (3, 5); then the map group: its standby (2), its primary (1).
    expect(ids({ direction: 'add', steps })).toEqual([4, 6, 3, 5, 2, 1])
  })

  it('removing: primaries first, then standbys', () => {
    const order = orderRestartSteps({ direction: 'remove', steps })
    const firstStandby = order.findIndex((s) => s.role === 'standby')
    expect(order.slice(0, firstStandby).every((s) => s.role === 'primary')).toBe(true)
    expect(order.slice(firstStandby).every((s) => s.role === 'standby')).toBe(true)
    expect(order.filter((s) => s.role === 'primary')).toHaveLength(3)
  })

  it('removing is the opposite of adding for a group: the primary comes before its standby', () => {
    const o = ids({ direction: 'remove', steps })
    expect(o.indexOf(3)).toBeLessThan(o.indexOf(4))
    const a = ids({ direction: 'add', steps })
    expect(a.indexOf(4)).toBeLessThan(a.indexOf(3))
  })

  it('direction none, or no plan, restarts nothing', () => {
    expect(orderRestartSteps({ direction: 'none', steps })).toEqual([])
    expect(orderRestartSteps(null)).toEqual([])
    expect(restartOrderText(null)).toBe('No instance restarts.')
  })

  it('the words say which end goes first', () => {
    expect(restartOrderText({ direction: 'add', steps })).toMatch(/^Standbys restart first/)
    expect(restartOrderText({ direction: 'remove', steps })).toMatch(/^Primaries restart first/)
  })

  it('names the restarts that are an outage', () => {
    expect(outageSteps({ direction: 'add', steps }).map((s) => s.instanceId)).toEqual([5])
    expect(outageSteps(null)).toEqual([])
  })
})

describe('the files of an extension', () => {
  it('verified when every one matches', () => {
    expect(worstDigest(['match', 'match'])).toBe('match')
  })
  it('a mismatch ("files changed") wins over a match', () => {
    expect(worstDigest(['match', 'mismatch'])).toBe('mismatch')
  })
  it('missing wins over mismatch, and mismatch over unknown', () => {
    expect(worstDigest(['mismatch', 'missing', 'match'])).toBe('missing')
    expect(worstDigest(['unknown', 'mismatch'])).toBe('mismatch')
  })
  it('unknown wins over match; nothing checked is unknown', () => {
    expect(worstDigest(['match', 'unknown'])).toBe('unknown')
    expect(worstDigest([])).toBe('unknown')
  })
  it('notApplicable only when every one is; next to a match it does not count', () => {
    expect(worstDigest(['notApplicable', 'notApplicable'])).toBe('notApplicable')
    expect(worstDigest(['notApplicable', 'match'])).toBe('match')
  })
  it('an entry takes the worst-of answer of the server, not a guess from its servers', () => {
    expect(entryDigest(entry({ digestState: 'mismatch' }))).toBe('mismatch')
    expect(entryDigest(entry())).toBe('match')
  })

  it('the servers that lack the files, and "on every server"', () => {
    const e = entry({
      servers: [
        {
          serverId: 'a',
          available: true,
          installedVersion: null,
          packageMatches: true,
          digestState: 'match',
        },
        {
          serverId: 'b',
          available: false,
          installedVersion: null,
          packageMatches: null,
          digestState: 'missing',
        },
        {
          serverId: 'c',
          available: true,
          installedVersion: null,
          packageMatches: false,
          digestState: 'mismatch',
        },
      ],
    })
    expect(lackingServers(e)).toEqual(['b', 'c'])
    expect(onEveryServer(e)).toBe(false)
    expect(onEveryServer(entry())).toBe(true)
    expect(onEveryServer(entry({ servers: [] }))).toBe(false)
  })

  it('a newer version is marked only for an installed extension whose target differs', () => {
    expect(hasNewerTested(entry({ installed: true, version: '1.5', targetVersion: '1.6' }))).toBe(
      true,
    )
    expect(hasNewerTested(entry({ installed: true, version: '1.6', targetVersion: '1.6' }))).toBe(
      false,
    )
    expect(hasNewerTested(entry({ installed: false, version: null }))).toBe(false)
  })
})

describe('the alerts of extension management', () => {
  it('counts the three kinds and nothing else', () => {
    const alerts = [
      { kind: 'extensionDiffers' },
      { kind: 'extensionDiffers' },
      { kind: 'preloadDiffers' },
      { kind: 'diskSpaceLow' },
    ]
    expect(countByKind(alerts)).toEqual({
      extensionDiffers: 2,
      extensionUnmanaged: 0,
      preloadDiffers: 1,
    })
  })
})

describe('a feature whose use could not be checked (state unknown)', () => {
  const unknownSet = set(
    feature('sharding', 'unknown'),
    feature('columnar', 'free'),
    feature('timepart', 'locked', 'x', 'r'),
  )

  it('is named, and the others are not', () => {
    expect(featureUnknown(unknownSet, 'sharding')).toBe(true)
    expect(featureUnknown(unknownSet, 'columnar')).toBe(false)
    expect(featureUnknown(unknownSet, 'timepart')).toBe(false)
    expect(featureUnknown(undefined, 'sharding')).toBe(false)
    expect(unknownFeatures(unknownSet)).toEqual(['sharding'])
  })

  it('is not a lock: no extension is named for it', () => {
    expect(featureLock(unknownSet, 'sharding')).toBeNull()
    expect(featureLocks(unknownSet).map((l) => l.feature)).toEqual(['timepart'])
  })

  it('every action that needs it gets the "could not be checked" text, so it is never enabled', () => {
    for (const action of ['distributeTable', 'distributeSchema'] as const) {
      const text = actionLockText(unknownSet, action)
      expect(text, action).toContain('Could not be checked on every server')
      expect(text).toBe(actionUnknownText(unknownSet, action))
    }
    expect(actionLockText(unknownSet, 'distributeTable')).toBe(unknownText('sharding'))
  })

  it('an action of a known feature is free, and a lock still names its extension', () => {
    expect(actionLockText(unknownSet, 'setTableStorage')).toBe('')
    expect(actionLockText(unknownSet, 'putPartitionPolicy')).toContain('Locked by x')
    expect(actionUnknownText(unknownSet, 'putPartitionPolicy')).toBe('')
  })

  it('the notChecked blocker is recognised', () => {
    expect(isNotChecked({ code: 'notChecked' })).toBe(true)
    expect(isNotChecked({ code: 'featureInUse' })).toBe(false)
  })

  it('switchView: a notChecked blocker disables the switch and is given as the reason', () => {
    const v = switchView(entry({ sw: { canTurnOn: false, blockers: [blocker('notChecked')] } }))
    expect(v).toMatchObject({ disabled: true, libraryStep: false })
    expect(v.blockers.map((b) => b.code)).toEqual(['notChecked'])
  })
})
