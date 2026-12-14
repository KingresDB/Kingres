// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The registry and the state of the extension mock (contract 0.35.0, phase 15). The registry is NOT a curated list: it holds
// plpgsql and pg_stat_statements (real names), the refused examples (citus, timescaledb, pg_mooncake: each overlaps something
// KingresDB already provides) and clearly named fixtures (`fixture_*`) that reach every state of the console: a pure-type
// extension, one with an index method and dependents, one that needs a preload library, and one that locks features.
import type { components } from '@/api/schema'

type S = components['schemas']
export type RegistryEntry = S['ExtensionCatalogEntry']
export type Dependent = S['ExtensionDependent']

export const FIXED_PRELOAD = ['kingres_shard', 'kingres_ledger', 'kingres_columnar']

interface Spec {
  name: string
  summary: string
  /** The paragraph of the registry; a fixture says what it stands for. */
  description?: string
  /** Other extensions of the registry that this one conflicts with (the registry lists a relation on both sides). */
  conflictsWith?: { name: string; text: string }[]
  status?: S['ExtensionStatus']
  classes?: S['ExtensionClass'][]
  placement?: S['ExtensionPlacement']
  reason?: string | null
  sqlState?: string | null
  version?: string
  libs?: string[]
  rank?: number | null
  locks?: S['FeatureName'][]
  needsFree?: S['FeatureName'][]
  limits?: string[]
  colour?: 'green' | 'amber' | 'red'
  conflicts?: { feature: S['FeatureName']; text: string }[]
  trustedOk?: boolean
  overlaps?: S['ExtensionCatalogEntry']['overlaps']
}

function entry(x: Spec): RegistryEntry {
  const version = x.version ?? '1.0'
  const libs = x.libs ?? []
  return {
    name: x.name,
    summary: x.summary,
    description:
      x.description ?? `${x.summary} This is the description of a fixture of the mock registry.`,
    extensionConflicts: x.conflictsWith ?? [],
    status: x.status ?? 'supported',
    classes:
      x.status === 'refused' ? [...(x.classes ?? []), 'refused'] : (x.classes ?? ['pureTypes']),
    placement: x.placement ?? 'everywhere',
    reason: x.reason ?? null,
    sqlState: x.sqlState ?? null,
    overlaps: x.overlaps ?? null,
    bundled: x.status !== 'refused',
    testedVersion: x.status === 'refused' ? null : version,
    versions: [
      { major: 18, versions: [version], defaultVersion: version },
      { major: 19, versions: [version], defaultVersion: version },
    ],
    preloadLibraries: libs,
    needsPreload: libs.length > 0,
    preloadRank: x.rank ?? null,
    schema: null,
    requires: [],
    locks: x.locks ?? [],
    needsFree: x.needsFree ?? [],
    limits: x.limits ?? [],
    compatibility: {
      colour: x.colour ?? ((x.limits ?? []).length > 0 ? 'amber' : 'green'),
      limits: x.limits ?? [],
      conflicts: x.conflicts ?? [],
    },
    trustedOk: x.trustedOk ?? true,
    network: false,
  }
}

export const REGISTRY_REVISION = 'mock-2026-11'

export function buildRegistry(): RegistryEntry[] {
  return [
    entry({
      name: 'plpgsql',
      summary: 'The procedural language of PostgreSQL.',
      description:
        'The PL/pgSQL procedural language of PostgreSQL: functions, procedures and DO blocks with variables, conditions, loops and exception handling around SQL. It is trusted, so a database owner can switch it on. Like every extension it needs sharding on in the database.',
      version: '1.0',
    }),
    entry({
      name: 'pg_stat_statements',
      summary: 'Statistics of the statements that ran, kept by every server.',
      description:
        'Records the statistics of every SQL statement that a server plans and runs, grouped by a normalised text. Its library must be in the preload list of every server (with a restart) before it is created, and creating it needs a superuser. It is per node: each node counts only what it runs.',
      classes: ['preload', 'hooks'],
      libs: ['pg_stat_statements'],
      rank: 10,
      version: '1.11',
      limits: [
        'The statistics are kept per server; a statement that is shipped to the groups counts on each one.',
      ],
      trustedOk: false,
    }),
    entry({
      name: 'fixture_types',
      summary: 'Fixture: an extension of types and functions only.',
      description:
        'A fixture of the mock registry: types and functions only, installed on every node. It is trusted, so a database owner can switch it on, and like every extension it needs sharding on in the database.',
      conflictsWith: [
        {
          name: 'fixture_index',
          text: 'Both solve the same fixture problem, so only one of them should be used.',
        },
      ],
      classes: ['pureTypes'],
      version: '1.6',
    }),
    entry({
      name: 'fixture_index',
      summary: 'Fixture: an extension with an index access method.',
      conflictsWith: [
        {
          name: 'fixture_types',
          text: 'Both solve the same fixture problem, so only one of them should be used.',
        },
      ],
      classes: ['indexMethods'],
      version: '2.1',
      limits: [
        'Works on distributed tables, but its functions run by the complete scan (no pushdown).',
        'Index build is slow while a bucket move runs.',
      ],
    }),
    entry({
      name: 'fixture_preload',
      summary: 'Fixture: an extension whose library must be preloaded first.',
      classes: ['preload', 'workers'],
      libs: ['fixture_preload'],
      rank: 20,
      version: '0.9',
      placement: 'mapGroup',
      limits: ['Installed on the map group only.'],
      trustedOk: false,
    }),
    entry({
      name: 'fixture_lock',
      summary: 'Fixture: an extension that locks KingresDB features while it is on.',
      classes: ['conflicting'],
      version: '3.0',
      locks: ['sharding', 'moves', 'timepart', 'columnar'],
      needsFree: ['sharding', 'timepart', 'columnar'],
      colour: 'red',
      limits: [],
      conflicts: [
        {
          feature: 'sharding',
          text: 'Locks out distributed tables, bucket moves, time partitions and columnar storage in this database.',
        },
      ],
      trustedOk: false,
    }),
    entry({
      name: 'citus',
      summary: 'Distributed tables for PostgreSQL.',
      description:
        'Citus: an extension that turns PostgreSQL into a distributed database. KingresDB refuses it: it does the same job as kingres_shard. It cannot be switched on.',
      conflictsWith: [
        {
          name: 'timescaledb',
          text: 'Both install planner and utility hooks and must be loaded through shared_preload_libraries; Citus must be the first library, so where both are used citus has to come before timescaledb. Both are refused by KingresDB.',
        },
      ],
      status: 'refused',
      classes: ['conflicting', 'hooks'],
      reason: 'Overlaps sharding (kingres_shard): KingresDB already provides this',
      sqlState: 'KE002',
      overlaps: 'sharding',
      colour: 'red',
      conflicts: [{ feature: 'sharding', text: 'Overlaps sharding (kingres_shard).' }],
    }),
    entry({
      name: 'timescaledb',
      summary: 'Time-series tables and continuous aggregates.',
      description:
        'TimescaleDB: a time-series extension with hypertables. KingresDB refuses it: it duplicates the time partitioning of kingres_timepart. It cannot be switched on.',
      conflictsWith: [
        {
          name: 'citus',
          text: 'Both install planner and utility hooks and must be loaded through shared_preload_libraries; Citus must be the first library, so where both are used citus has to come before timescaledb. Both are refused by KingresDB.',
        },
      ],
      status: 'refused',
      classes: ['conflicting', 'hooks', 'workers'],
      reason: 'Overlaps time partitions (kingres_timepart): KingresDB already provides this',
      sqlState: 'KE002',
      overlaps: 'timePartitioning',
      colour: 'red',
      conflicts: [{ feature: 'timepart', text: 'Overlaps time partitions (kingres_timepart).' }],
    }),
    entry({
      name: 'pg_mooncake',
      summary: 'A columnar table engine.',
      status: 'refused',
      classes: ['conflicting'],
      reason: 'Overlaps columnar storage (kingres_columnar): KingresDB already provides this',
      sqlState: 'KE002',
      overlaps: 'columnar',
      colour: 'red',
      conflicts: [{ feature: 'columnar', text: 'Overlaps columnar storage (kingres_columnar).' }],
    }),
  ]
}

export interface InstalledExt {
  version: string
  schema: string
}

/** What the mock keeps for the extensions; created on first use. */
export interface ExtensionsState {
  /** Installed extensions by database. */
  installed: Record<string, Record<string, InstalledExt>>
  /** Objects that depend on an extension, by `database/extension`. */
  dependents: Record<string, Dependent[]>
  preload: {
    extra: string[]
    running: Record<string, string[]>
    configured: Record<string, string[]>
  }
  knobs: {
    /** The database cannot take a cluster-wide install (sharding is off in it, or the sharding extension is too old): 422 unsupported_operation, blocker unsupportedHere. */
    old: boolean
    /** The features operation answers 422 unsupported_operation (an older server). */
    noFeatures: boolean
    /** Servers that cannot be read. */
    unreachable: string[]
    /** `extension@server`: the files are not there. */
    noPackage: Set<string>
    /** `extension@server`: the digest of the files is not the registry's ("files changed"). */
    changed: Set<string>
    /** Extensions whose versions differ between servers (KE003). */
    mismatch: Set<string>
    /** `extension@server`: the extension exists on the other servers and not on this one (made with SQL, for example by pg_restore). */
    partial: Set<string>
    /** Features whose use cannot be read on every server (FeatureState unknown). */
    unknownFeatures: Set<string>
    /** Every check of a switch-on could not be made (the blocker notChecked). */
    notChecked: boolean
    /** The next extension or preload task ends failed with this code. */
    failWith: string | null
  }
}

export function createExtensionsState(serverIds: string[]): ExtensionsState {
  const running: Record<string, string[]> = {}
  const configured: Record<string, string[]> = {}
  for (const id of serverIds) {
    running[id] = [...FIXED_PRELOAD, 'pg_stat_statements']
    configured[id] = [...FIXED_PRELOAD, 'pg_stat_statements']
  }
  return {
    installed: {
      shop: {
        plpgsql: { version: '1.0', schema: 'pg_catalog' },
        fixture_index: { version: '2.1', schema: 'public' },
      },
      reports: {
        plpgsql: { version: '1.0', schema: 'pg_catalog' },
        fixture_types: { version: '1.6', schema: 'public' },
      },
    },
    dependents: {
      'shop/plpgsql': [
        { kind: 'function', name: 'public.refresh_totals()', serverId: null },
        { kind: 'function', name: 'public.audit_row()', serverId: null },
      ],
      'shop/fixture_index': [
        { kind: 'index', name: 'public.customers_name_idx', serverId: null },
        { kind: 'index', name: 'public.orders_note_idx', serverId: null },
        { kind: 'column', name: 'public.customers.name_vec', serverId: null },
      ],
      'reports/plpgsql': [{ kind: 'function', name: 'public.month_end()', serverId: null }],
    },
    preload: { extra: ['pg_stat_statements'], running, configured },
    knobs: {
      old: false,
      noFeatures: false,
      unreachable: [],
      noPackage: new Set(),
      changed: new Set(),
      mismatch: new Set(),
      partial: new Set(),
      failWith: null,
      unknownFeatures: new Set(),
      notChecked: false,
    },
  }
}
