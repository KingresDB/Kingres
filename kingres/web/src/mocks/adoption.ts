// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The mock of the adoption of an existing database (issue 59; contract 0.91.0, a placeholder revision). Three databases that SQL made:
// `kexp` (adoptable, owned by a superuser: a warning to acknowledge), `legacy_ledger` (has the ledger already: needs the mode Opt-in)
// and `Old Reports` (a name that no operation can handle: refused).
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { accepted, ok, problem, validationFailed } from './http'
import type { Ctx, Handler } from './http'
import { createTask } from './state'
import type { MockState } from './state'

type S = components['schemas']
const body = <T>(c: Ctx): T => (c.body ?? {}) as T

interface Unmanaged {
  name: string
  owner: string
  ledger: boolean
  checks: S['AdoptionCheck'][]
}

const info = (code: string, message: string): S['AdoptionCheck'] => ({
  code,
  severity: 'info',
  message,
})

function seed(): Unmanaged[] {
  return [
    {
      name: 'kexp',
      owner: 'app_rw',
      ledger: false,
      checks: [
        {
          code: 'search_path_objects',
          severity: 'warn',
          message:
            'The schema public holds functions, operators or types that no extension owns (function public.helper(text)). Acknowledge that you trust them.',
        },
        info(
          'missing_on',
          'The database does not exist on some servers (it was made by SQL on one). It stays so: adoption creates no database anywhere.',
        ),
        info(
          'ledger_adds_event_triggers',
          'Choosing the ledger installs kingres_ledger: it adds event triggers and cannot be removed.',
        ),
      ],
    },
    {
      name: 'legacy_ledger',
      owner: 'app_rw',
      ledger: true,
      checks: [
        info(
          'ledger_present',
          'The ledger extension is installed (version 0.3). Adoption keeps its chain; the mode must be optIn.',
        ),
      ],
    },
    {
      name: 'Old Reports',
      owner: 'app_rw',
      ledger: false,
      checks: [
        {
          code: 'name_unsupported',
          severity: 'refuse',
          message:
            'No operation of the control plane can handle this name. Rename the database first: ALTER DATABASE ... RENAME TO.',
        },
      ],
    },
  ]
}

const stores = new WeakMap<MockState, Unmanaged[]>()
const of = (s: MockState): Unmanaged[] => {
  let l = stores.get(s)
  if (!l) stores.set(s, (l = seed()))
  return l
}

const refusals = (u: Unmanaged) => u.checks.filter((c) => c.severity === 'refuse')

function preflight(u: Unmanaged): S['DatabaseAdoptionPreflight'] {
  const order = { refuse: 0, warn: 1, info: 2 } as const
  return {
    adoptable: refusals(u).length === 0,
    checks: [...u.checks].sort((a, b) => order[a.severity] - order[b.severity]),
    detected: {
      owner: u.owner,
      encoding: 'UTF8',
      lcCollate: 'en_US.UTF-8',
      lcCtype: 'en_US.UTF-8',
      localeProvider: 'libc',
      durability: 'sync',
      ledger: {
        present: u.ledger,
        version: u.ledger ? '0.3' : null,
        chainId: u.ledger ? 'ab'.repeat(32) : null,
      },
      extensions: ['plpgsql 1.0'],
      existsOn: ['10.0.0.11'],
      missingOn: ['10.0.0.12'],
    },
  }
}

export function adoptionHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    listUnmanagedDatabases: (c) =>
      ok({
        items: of(c.s).map((u) => ({
          name: u.name,
          owner: u.owner,
          encoding: 'UTF8',
          sizeBytes: 52_428_800,
          adoptable: refusals(u).length === 0,
          refusalCount: refusals(u).length,
        })),
      } satisfies S['UnmanagedDatabaseList']),
    getDatabaseAdoption: (c) => {
      const name = c.params.databaseName ?? ''
      if (c.s.databases.some((d) => d.info.name === name))
        throw problem('adoption_refused', 'The database cannot be adopted: already_managed.')
      const u = of(c.s).find((x) => x.name === name)
      if (!u) throw problem('not_found', `Database "${name}" does not exist.`)
      return ok(preflight(u))
    },
    adoptDatabase: (c) => {
      const s = c.s
      const name = c.params.databaseName ?? ''
      const b = body<S['AdoptDatabaseRequest']>(c)
      const list = of(s)
      const u = list.find((x) => x.name === name)
      if (!u) throw problem('not_found', `Database "${name}" does not exist.`)
      if (b.confirm !== name)
        throw validationFailed([
          {
            field: '/confirm',
            message: 'Repeat the database name to confirm.',
            code: 'confirm_mismatch',
          },
        ])
      if (refusals(u).length > 0)
        throw problem(
          'adoption_refused',
          `The database cannot be adopted: ${refusals(u)
            .map((r) => r.code)
            .join(', ')}.`,
        )
      if (u.ledger && b.ledger?.mode !== 'optIn')
        throw problem('adoption_refused', 'The database cannot be adopted: ledger_requires_optin.')
      const missing = u.checks.filter(
        (x) => x.severity === 'warn' && !(b.acknowledge ?? []).includes(x.code),
      )
      if (missing.length > 0)
        throw validationFailed(
          missing.map((m) => ({
            field: '/acknowledge',
            message: `the warning ${m.code} is not acknowledged`,
            code: 'not_acknowledged',
          })),
        )
      return accepted(
        createTask(s, {
          kind: 'database.adopt',
          subject: { type: 'database', id: name },
          steps: ['Check the database again', 'Register the database'],
          apply: () => {
            const idx = list.indexOf(u)
            if (idx >= 0) list.splice(idx, 1)
            const mode = u.ledger || b.ledger?.mode === 'optIn' ? 'optIn' : 'off'
            s.databases.push({
              info: {
                name,
                status: 'ready',
                general: {
                  owner: b.general?.owner ?? u.owner,
                  encoding: 'UTF8',
                  lcCollate: 'en_US.UTF-8',
                  lcCtype: 'en_US.UTF-8',
                  connectionLimit: -1,
                },
                sharding: {
                  enabled: false,
                  bucketCount: null,
                  mode: 'row',
                  distributeNewSchemas: false,
                },
                replication: {
                  durability: b.replication?.durability ?? 'sync',
                  replicaCount: s.settings.defaultReplicaCount,
                },
                ledger: { mode, digestIntervalSeconds: b.ledger?.digestIntervalSeconds ?? 3600 },
                stats: {
                  sizeBytes: 52_428_800,
                  tableCount: 3,
                  activeConnections: 0,
                  transactionsPerSecond: 0,
                },
                health: { underReplicatedBuckets: 0, unavailableBuckets: 0 },
                ledgerSummary: { verificationState: 'never', lastVerifiedBlockHeight: null },
                rebalanceRequired: false,
                managed: true,
                adoption: {
                  adoptedAt: new Date().toISOString(),
                  adoptedBy: s.session?.username ?? 'admin',
                  taskId: null,
                },
                createdBy: s.session?.username ?? 'admin',
                createdAt: new Date().toISOString(),
              },
              tables: [],
              colocations: [],
              buckets: new Map(),
            })
          },
        }),
      )
    },
  }
}
