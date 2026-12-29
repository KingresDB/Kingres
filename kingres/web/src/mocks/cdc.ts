// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The 33 operations of the tag `Cdc` (contract 0.56.0, phase 25, mirrors) for the mock API. The mock plays a working runtime: a
// preflight finds what a preflight finds, a start makes the mirror stream, a truncate that a test plants blocks a table, and the cutover
// goes through its five steps. It refuses as the server does: 403 `cdc_disabled` while the switch is off, 409 `mirror_active`, the
// confirmation texts, the acknowledgements. A source never has a secret in any answer.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import {
  accepted,
  created,
  noContent,
  ok,
  problem,
  validationFailed,
  type Ctx,
  type Handler,
} from './http'
import { createTask, nowIso, type MockState } from './state'
import { addressRefused } from './livetransfer'
import { cdcSwitches, cdcTest } from './cdc-data'

type S = components['schemas']
type Table = S['CdcMirrorTable']

/** What a test may set: a planted problem for the next preflight, and a failure for the next cutover or finish. */
export const cdcPlant = {
  blocker: null as string | null,
  cutoverFail: null as null | 'writers_active' | 'verification_failed',
  /** A generated column of the source whose values are not carried (the plan names it). */
  generatedColumn: false,
}

interface MirrorRec {
  m: S['CdcMirror']
  tables: Table[]
  events: S['CdcEvent'][]
  guard: 'ok' | 'broken'
  cutover: S['CdcCutover'] | null
  /** The state before a pause, so that a resume goes back to it. */
  before: S['CdcMirrorState']
}

interface CdcState {
  sources: S['CdcSource'][]
  mirrors: MirrorRec[]
  nextSource: number
  nextMirror: number
  nextEvent: number
}

const states = new WeakMap<MockState, CdcState>()

/** The mock state of the mirrors of one mock cluster. */
export function cdcOf(s: MockState): CdcState {
  let c = states.get(s)
  if (!c) {
    c = { sources: [], mirrors: [], nextSource: 1, nextMirror: 1, nextEvent: 1 }
    states.set(s, c)
  }
  return c
}

/** Whether a connector reports a truncate (mirrors of such a source can block or apply it); the console assumes the same by kind. */
const NO_TRUNCATE: S['CdcSourceKind'][] = ['sqlserver', 'oracle', 'db2']

const on = (c: Ctx): CdcState => {
  if (!c.s.settings.cdc?.enabled)
    throw problem(
      'cdc_disabled',
      'An administrator must turn on cdc.enabled in the cluster settings.',
    )
  return cdcOf(c.s)
}
const body = <T>(c: Ctx): T => (c.body ?? {}) as T
const num = (c: Ctx, name: string): number => Number(c.params[name])
const who = (c: Ctx): string => c.s.session?.username ?? 'system'

function sourceOf(c: Ctx, st: CdcState): S['CdcSource'] {
  const s = st.sources.find((x) => x.sourceId === num(c, 'sourceId'))
  if (!s) throw problem('not_found', 'There is no such source.')
  return s
}
function mirrorOf(c: Ctx, st: CdcState): MirrorRec {
  const m = st.mirrors.find((x) => x.m.mirrorId === num(c, 'mirrorId'))
  if (!m) throw problem('not_found', 'There is no such mirror.')
  return m
}
function tableOf(c: Ctx, rec: MirrorRec): Table {
  const t = rec.tables.find(
    (x) => x.sourceSchema === c.params.schemaName && x.sourceTable === c.params.tableName,
  )
  if (!t) throw problem('not_found', 'There is no such table in the mirror.')
  return t
}

function journal(
  st: CdcState,
  rec: MirrorRec,
  code: string,
  table: string | null = null,
  detail: Record<string, unknown> | null = null,
): void {
  rec.events.unshift({ eventId: st.nextEvent++, at: nowIso(), code, table, detail })
}

/** The record as the contract shows it: the per-state summary of the tables and the reason of a pause. */
function view(rec: MirrorRec): S['CdcMirror'] {
  const byState: Record<string, number> = {}
  for (const t of rec.tables) byState[t.state] = (byState[t.state] ?? 0) + 1
  const blocked = rec.tables.find((t) => t.state === 'blocked')
  if (rec.m.state === 'paused' && blocked) rec.m.stateDetail = 'table_blocked'
  else if (rec.m.stateDetail === 'table_blocked') rec.m.stateDetail = null
  rec.m.tables = { total: rec.tables.length, byState }
  return { ...rec.m }
}

const ACTIVE: S['CdcMirrorState'][] = [
  'preflight',
  'preparing',
  'snapshotting',
  'streaming',
  'degraded',
  'paused',
  'stopping',
  'cutover',
  'finishing',
]
const RUNNING: S['CdcMirrorState'][] = [
  'snapshotting',
  'streaming',
  'degraded',
  'paused',
  'cutover',
]

const taskFor = (
  c: Ctx,
  rec: MirrorRec,
  kind: Parameters<typeof createTask>[1]['kind'],
  steps: string[],
  apply: () => void,
  extra: Partial<Parameters<typeof createTask>[1]> = {},
) =>
  createTask(c.s, {
    kind,
    subject: { type: 'cdc', id: String(rec.m.mirrorId) },
    steps,
    apply,
    ...extra,
  })

function settle(rec: MirrorRec): void {
  // A blocked table pauses the whole mirror (decision P25-11); with no blocked table a paused mirror that was paused for it goes on.
  const blocked = rec.tables.some((t) => t.state === 'blocked')
  if (rec.m.state === 'streaming' && blocked && rec.m.onBlockedTable === 'pause')
    rec.m.state = 'paused'
  if (rec.m.state === 'paused' && !blocked && rec.m.stateDetail === 'table_blocked')
    rec.m.state = 'streaming'
}

function plan(rec: MirrorRec, source: S['CdcSource']): Record<string, unknown> {
  const tables = rec.tables
    .filter((t) => t.state !== 'released')
    .map((t) => ({
      name: `${t.sourceSchema}.${t.sourceTable}`,
      ...(t.state === 'excluded' ? { excluded: true } : {}),
      verify: 'keys',
      cannotSee: 'a column that the mapping left out',
      estimatedBytes: Math.max(1, t.rowsApplied) * 120,
    }))
  return {
    mirrorId: rec.m.mirrorId,
    kind: source.kind,
    tables,
    sequences: [{ name: 'public.orders_id_seq', disposition: 'set', value: 4100 }],
    foreignKeys: [{ name: 'orders_customer_fk', disposition: 'create', validate: true }],
    columnDefaults: [{ table: 'public.orders', column: 'status', expression: "'new'::text" }],
    defaultsPlanned: true,
    generatedNotCarried: cdcPlant.generatedColumn
      ? [{ table: 'public.orders', column: 'total', reason: 'PostgreSQL 17 does not publish it' }]
      : [],
    generatedPlanned: true,
    notCarried: ['view public.order_totals', 'trigger orders_audit'],
    quietSeconds: 30,
    sequenceMargin: 1000,
    owner: 'app_rw',
    writersHowTo: [
      `Stop every application that writes to ${source.databaseName}, or revoke its write privileges, on the source.`,
      'The product runs none of this: the source belongs to its administrator.',
    ],
  }
}

const planDigest = (rec: MirrorRec, source: S['CdcSource']): string => {
  const text = JSON.stringify(plan(rec, source))
  let h = 0
  for (const ch of text) h = (h * 31 + ch.charCodeAt(0)) >>> 0
  return `plan-${h.toString(16).padStart(8, '0')}`
}

function requiredCutoverAcks(verification: string): string[] {
  return verification === 'counts' ? ['verification_counts_only'] : []
}

export function cdcHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    // --- sources
    listCdcSources: (c) => ok({ items: [...on(c).sources] }),
    getCdcSource: (c) => ok(sourceOf(c, on(c))),
    createCdcSource: (c) => {
      const st = on(c)
      const b = body<S['CdcSourceCreate']>(c)
      const errors: { field: string; message: string }[] = []
      if (!b.name?.trim()) errors.push({ field: '/name', message: 'The name is required.' })
      if (!b.host?.trim()) errors.push({ field: '/host', message: 'The address is required.' })
      if (!Number.isInteger(b.port) || b.port < 1 || b.port > 65535)
        errors.push({ field: '/port', message: 'The port is 1 to 65535.' })
      if (!b.databaseName?.trim())
        errors.push({ field: '/databaseName', message: 'The database is required.' })
      if (!b.userName?.trim())
        errors.push({ field: '/userName', message: 'The account is required.' })
      if (errors.length) throw validationFailed(errors)
      if (addressRefused(b.host))
        throw problem('address_refused', 'The cluster does not connect to this address.')
      if (b.password && !cdcSwitches.sealed)
        throw problem(
          'credential_seal_unavailable',
          'A server cannot open the key of the credential store.',
        )
      if (st.sources.some((x) => x.name === b.name))
        throw problem('already_exists', 'A source of this name exists.')
      const src: S['CdcSource'] = {
        sourceId: st.nextSource++,
        name: b.name,
        kind: b.kind,
        host: b.host,
        port: b.port,
        databaseName: b.databaseName,
        container: b.container ?? null,
        instance: b.instance ?? null,
        userName: b.userName,
        sslmode: b.sslmode,
        caDigest: b.rootCertificate ? 'a'.repeat(64) : null,
        hasPassword: Boolean(b.password),
        createdBy: who(c),
        createdAt: nowIso(),
        lastTest: null,
      }
      st.sources.push(src)
      return created(src)
    },
    updateCdcSource: (c) => {
      const st = on(c)
      const src = sourceOf(c, st)
      const b = body<S['CdcSourceUpdate']>(c)
      const moved = (
        ['kind', 'host', 'port', 'userName', 'databaseName', 'container', 'instance'] as const
      ).some((k) => b[k] !== undefined && b[k] !== src[k])
      const secret = Boolean(b.password || (b.clientCertificate && b.clientKey))
      if (moved && !secret)
        throw problem(
          'secret_rebind_required',
          'The address or the login changed: give the secret again.',
        )
      if (
        moved &&
        st.mirrors.some((m) => m.m.sourceId === src.sourceId && ACTIVE.includes(m.m.state))
      )
        throw problem('mirror_active', 'An active mirror uses this source.')
      if (b.host !== undefined && addressRefused(b.host))
        throw problem('address_refused', 'The cluster does not connect to this address.')
      Object.assign(src, {
        ...(b.kind !== undefined ? { kind: b.kind } : {}),
        ...(b.host !== undefined ? { host: b.host } : {}),
        ...(b.port !== undefined ? { port: b.port } : {}),
        ...(b.databaseName !== undefined ? { databaseName: b.databaseName } : {}),
        ...(b.userName !== undefined ? { userName: b.userName } : {}),
        ...(b.sslmode !== undefined ? { sslmode: b.sslmode } : {}),
        ...(secret ? { hasPassword: Boolean(b.password) || src.hasPassword } : {}),
        lastTest: null,
      })
      return ok(src)
    },
    deleteCdcSource: (c) => {
      const st = on(c)
      const src = sourceOf(c, st)
      if (st.mirrors.some((m) => m.m.sourceId === src.sourceId))
        throw problem('source_in_use', 'A mirror that is not deleted uses this source.')
      st.sources = st.sources.filter((x) => x !== src)
      return noContent()
    },
    testCdcSource: (c) => {
      const src = sourceOf(c, on(c))
      const names = ['reachable', 'tls', 'version', 'privileges', 'settings', 'driver', 'runner']
      const code = cdcTest.code
      const failedAt =
        code === 'ok'
          ? names.length
          : Math.max(1, names.findIndex((n) => code.startsWith(n)) + 1 || 1)
      const out: S['CdcSourceTest'] = {
        code,
        serverVersion: failedAt >= 3 ? '16.4' : null,
        checks: names.slice(0, failedAt).map((name, i) => ({
          name,
          ok: code === 'ok' || i < failedAt - 1,
          serverId: name === 'runner' || name === 'driver' ? (c.s.servers[0]?.id ?? null) : null,
        })),
      }
      src.lastTest = { at: nowIso(), code, serverVersion: out.serverVersion }
      return ok(out)
    },

    // --- mirrors
    listCdcMirrors: (c) => ok({ items: on(c).mirrors.map(view) }),
    getCdcMirror: (c) => ok(view(mirrorOf(c, on(c)))),
    createCdcMirror: (c) => {
      const st = on(c)
      const b = body<S['CdcMirrorCreate']>(c)
      const errors: { field: string; message: string }[] = []
      if (!b.name?.trim()) errors.push({ field: '/name', message: 'The name is required.' })
      if (!b.databaseName?.trim())
        errors.push({ field: '/databaseName', message: 'The target database is required.' })
      const src = st.sources.find((x) => x.sourceId === b.sourceId)
      if (!src) errors.push({ field: '/sourceId', message: 'There is no such source.' })
      const hb = b.options?.heartbeatTable
      if (hb !== undefined && hb !== null && src) {
        if (src.kind !== 'db2')
          errors.push({
            field: '/options/heartbeatTable',
            message: 'only a Db2 source has a heartbeat table',
          })
        else if (
          typeof hb !== 'string' ||
          !/^[A-Z][A-Z0-9_$#]{0,127}\.[A-Z][A-Z0-9_$#]{0,127}$/.test(hb)
        )
          errors.push({
            field: '/options/heartbeatTable',
            message: 'must be SCHEMA.TABLE in upper case',
          })
      }
      if (errors.length || !src) throw validationFailed(errors)
      if (st.mirrors.some((x) => x.m.name === b.name))
        throw problem('already_exists', 'A mirror of this name exists.')
      const fold = (v: string): string =>
        (b.nameCase ?? 'lower') === 'lower' ? v.toLowerCase() : v
      const now = nowIso()
      const rec: MirrorRec = {
        m: {
          mirrorId: st.nextMirror++,
          name: b.name,
          sourceId: src.sourceId,
          databaseName: b.databaseName,
          state: 'draft',
          stateDetail: null,
          nameCase: b.nameCase ?? 'lower',
          onTruncate: b.onTruncate ?? 'block',
          onBlockedTable: b.onBlockedTable ?? 'pause',
          snapshotMode: b.snapshotMode ?? 'auto',
          options: { ...(b.options ?? {}), truncateReported: !NO_TRUNCATE.includes(src.kind) },
          lagSeconds: null,
          position: null,
          tables: { total: 0, byState: {} },
          createdBy: who(c),
          createdAt: now,
          updatedAt: now,
          startedAt: null,
          stoppedAt: null,
        },
        tables: (b.tables ?? []).map((t) => ({
          sourceSchema: t.sourceSchema,
          sourceTable: t.sourceTable,
          targetSchema: t.targetSchema ?? fold(t.sourceSchema),
          targetTable: t.targetTable ?? fold(t.sourceTable),
          kind: t.kind ?? 'local',
          state: 'pending',
          insertOnly: t.insertOnly ?? false,
          blockedCode: null,
          skippedEvents: 0,
          onTruncate: t.onTruncate ?? 'inherit',
          rowsCopied: 0,
          rowsApplied: 0,
          lastCode: null,
        })),
        events: [],
        guard: 'ok',
        cutover: null,
        before: 'streaming',
      }
      st.mirrors.push(rec)
      journal(st, rec, 'created')
      return created(view(rec))
    },
    updateCdcMirror: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      if (!['draft', 'ready', 'paused'].includes(rec.m.state))
        throw problem('mirror_active', 'The mirror is running: pause it first.')
      const b = body<S['CdcMirrorUpdate']>(c)
      if (b.nameCase) rec.m.nameCase = b.nameCase
      if (b.onBlockedTable) rec.m.onBlockedTable = b.onBlockedTable
      if (b.snapshotMode) rec.m.snapshotMode = b.snapshotMode
      // `options` replaces the whole object (contract 0.56.0); `truncateReported` is the mock's own mark of the connector.
      if (b.options)
        rec.m.options = { ...b.options, truncateReported: rec.m.options.truncateReported }
      if (b.tables)
        rec.tables = b.tables.map((t) => ({
          sourceSchema: t.sourceSchema,
          sourceTable: t.sourceTable,
          targetSchema: t.targetSchema ?? t.sourceSchema,
          targetTable: t.targetTable ?? t.sourceTable,
          kind: t.kind ?? 'local',
          state: 'pending',
          insertOnly: t.insertOnly ?? false,
          blockedCode: null,
          skippedEvents: 0,
          onTruncate: t.onTruncate ?? 'inherit',
          rowsCopied: 0,
          rowsApplied: 0,
          lastCode: null,
        }))
      rec.m.updatedAt = nowIso()
      return ok(view(rec))
    },
    deleteCdcMirror: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      if (rec.m.state === 'cutover')
        throw problem('cutover_open', 'A cutover is open: cancel it first.')
      if (rec.m.state === 'finishing') throw problem('finish_committed', 'The finish is committed.')
      if (!['draft', 'ready', 'failed', 'stopped'].includes(rec.m.state))
        throw problem('mirror_active', 'The mirror is active: stop it first.')
      const t = taskFor(c, rec, 'cdc.abandon', ['remove'], () => {
        st.mirrors = st.mirrors.filter((x) => x !== rec)
      })
      return accepted(t)
    },
    updateCdcMirrorSettings: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const b = body<S['CdcMirrorSettingsUpdate']>(c)
      if (b.onTruncate === undefined && b.tables === undefined)
        throw validationFailed([{ field: '/', message: 'at least one property is required' }])
      const errors: { field: string; message: string }[] = []
      if (b.onTruncate !== undefined && b.onTruncate !== 'block' && b.onTruncate !== 'apply')
        errors.push({ field: '/onTruncate', message: 'must be block or apply' })
      for (const [i, t] of (b.tables ?? []).entries())
        if (!['inherit', 'block', 'apply'].includes(t.onTruncate))
          errors.push({
            field: `/tables/${i}/onTruncate`,
            message: 'must be inherit, block or apply',
          })
      if (errors.length) throw validationFailed(errors)
      if (!RUNNING.includes(rec.m.state))
        throw problem(
          'settings_not_applicable',
          'The mirror is not running: the setting has no meaning in this state.',
        )
      const changes: { scope: string; old: string; new: string }[] = []
      if (b.onTruncate !== undefined && b.onTruncate !== rec.m.onTruncate) {
        changes.push({ scope: 'mirror', old: rec.m.onTruncate, new: b.onTruncate })
        rec.m.onTruncate = b.onTruncate
      }
      for (const t of b.tables ?? []) {
        const row = rec.tables.find((x) => x.sourceSchema === t.schema && x.sourceTable === t.table)
        if (!row) throw problem('not_found', `The mirror has no table ${t.schema}.${t.table}.`)
        if (row.onTruncate !== t.onTruncate) {
          changes.push({ scope: `${t.schema}.${t.table}`, old: row.onTruncate, new: t.onTruncate })
          row.onTruncate = t.onTruncate
        }
      }
      if (changes.length) journal(st, rec, 'settings_changed', null, { by: who(c), changes })
      rec.m.updatedAt = nowIso()
      const last = rec.events.find((e) => e.code === 'settings_changed')
      return ok({
        onTruncate: rec.m.onTruncate,
        tables: rec.tables.map((t) => ({
          schema: t.sourceSchema,
          table: t.sourceTable,
          onTruncate: t.onTruncate,
        })),
        changedBy: last ? String((last.detail as { by?: string } | null)?.by ?? '') || null : null,
        changedAt: last?.at ?? null,
      } satisfies S['CdcMirrorSettings'])
    },
    preflightCdcMirror: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      if (!['draft', 'ready'].includes(rec.m.state))
        throw problem('mirror_active', 'Only a draft or a ready mirror can be checked.')
      const src = st.sources.find((x) => x.sourceId === rec.m.sourceId)!
      rec.m.state = 'preflight'
      const t = taskFor(c, rec, 'cdc.preflight', ['connect', 'inspect', 'report'], () => {
        const acks = [
          ...(src.kind === 'db2' && rec.m.options.heartbeatTable
            ? [
                {
                  code: 'connector_writes:db2',
                  text: 'The Db2 connector updates one row of the heartbeat table every few seconds; nothing else is written to the source.',
                },
              ]
            : []),
          ...(NO_TRUNCATE.includes(src.kind)
            ? [
                {
                  code: 'truncate_not_seen',
                  text: 'This connector does not report a truncate on the source: a truncate there leaves the copy diverged and no message says so.',
                },
              ]
            : []),
          {
            code: `snapshot_locks:${src.kind}`,
            text: 'The copy takes a read lock on the source for the time of the first snapshot.',
          },
        ]
        const blockers = cdcPlant.blocker
          ? [
              {
                code: cdcPlant.blocker,
                text: 'The source needs a change before the mirror can start.',
                statements: ['ALTER SYSTEM SET wal_level = logical;'],
              },
            ]
          : []
        const digest = `pf-${rec.m.mirrorId}-${rec.events.length}`
        rec.m.options = {
          ...rec.m.options,
          preflight: {
            digest,
            blockers,
            acknowledgements: acks,
            notes: ['The snapshot reads every table once.', 'Nothing is written to the source.'],
            statements: [],
            estimates: { copyBytes: 120_000_000, seconds: 90 },
          },
        }
        rec.m.state = blockers.length ? 'draft' : 'ready'
        journal(st, rec, 'preflight_done', null, { blockers: blockers.length })
      })
      return accepted(t)
    },
    startCdcMirror: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const b = body<S['CdcMirrorStart']>(c)
      if (rec.m.state !== 'ready')
        throw problem('mirror_active', 'Only a mirror that is ready can be started.')
      const pf = rec.m.options.preflight as
        { digest: string; acknowledgements: { code: string }[] } | undefined
      if (!pf || pf.digest !== b.preflightDigest)
        throw problem(
          'preflight_stale',
          'The preflight changed since the report was read: read it again.',
        )
      for (const a of pf.acknowledgements)
        if (!(b.acknowledge ?? []).includes(a.code))
          throw problem('ack_required', `The acknowledgement ${a.code} is required.`)
      if (cdcSwitches.packageMissing)
        throw problem(
          'package_missing',
          `The server ${c.s.servers[0]?.id ?? ''} does not have the optional package.`,
        )
      rec.m.state = 'preparing'
      const t = taskFor(c, rec, 'cdc.prepare', ['prepare', 'guard', 'snapshot'], () => {
        rec.m.state = 'streaming'
        rec.m.startedAt = nowIso()
        rec.m.lagSeconds = 1
        rec.m.position = '0/16B3748'
        for (const x of rec.tables) {
          x.state = 'mirrored'
          x.rowsCopied = 1200
          x.rowsApplied = 1200
        }
        journal(st, rec, 'started')
      })
      return accepted(t)
    },
    pauseCdcMirror: (c) => {
      const rec = mirrorOf(c, on(c))
      if (!['streaming', 'degraded', 'snapshotting'].includes(rec.m.state))
        throw problem('conflict', 'The mirror is not in a state that can be paused.')
      rec.before = rec.m.state
      rec.m.state = 'paused'
      journal(cdcOf(c.s), rec, 'paused', null, { by: who(c) })
      return ok(view(rec))
    },
    resumeCdcMirror: (c) => {
      const rec = mirrorOf(c, on(c))
      if (rec.m.state !== 'paused') throw problem('conflict', 'The mirror is not paused.')
      const blocked = rec.tables.find((t) => t.state === 'blocked')
      if (blocked)
        throw problem(
          'conflict',
          `The table ${blocked.sourceSchema}.${blocked.sourceTable} is blocked: decide it first.`,
        )
      rec.m.state = rec.before
      journal(cdcOf(c.s), rec, 'resumed', null, { by: who(c) })
      return ok(view(rec))
    },
    stopCdcMirror: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const b = body<S['CdcMirrorStop']>(c)
      if (b.confirm !== 'stop the mirror')
        throw validationFailed([
          { field: '/confirm', message: 'must be the text "stop the mirror"' },
        ])
      if (b.tables !== 'keep' && b.tables !== 'drop')
        throw validationFailed([{ field: '/tables', message: 'must be keep or drop' }])
      if (!RUNNING.includes(rec.m.state) && rec.m.state !== 'streaming')
        throw problem('conflict', 'The mirror is not running.')
      rec.m.state = 'stopping'
      const t = taskFor(
        c,
        rec,
        'cdc.stop',
        ['stop the applier', b.tables === 'drop' ? 'drop the tables' : 'release the tables'],
        () => {
          rec.m.state = 'stopped'
          rec.m.stoppedAt = nowIso()
          for (const x of rec.tables) x.state = 'released'
          journal(st, rec, 'stopped', null, { tables: b.tables })
        },
      )
      return accepted(t)
    },
    resnapshotCdcMirror: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const b = body<S['CdcMirrorResnapshot']>(c)
      if (b.confirm !== 'copy the tables again')
        throw validationFailed([
          { field: '/confirm', message: 'must be the text "copy the tables again"' },
        ])
      const kind = st.sources.find((s) => s.sourceId === rec.m.sourceId)?.kind
      if (kind && kind !== 'postgres')
        throw problem(
          'runner_unavailable',
          `A table of a mirror of the ${kind} kind cannot be copied again on its own in this version. Stop the mirror, drop or rename its target tables (a new mirror refuses a table that exists), and create and start a new mirror.`,
        )
      const names = b.tables?.length
        ? b.tables
        : rec.tables.map((t) => `${t.sourceSchema}.${t.sourceTable}`)
      for (const n of names)
        if (!(b.acknowledge ?? []).includes(`table_unavailable:${n}`))
          throw problem('ack_required', `The acknowledgement table_unavailable:${n} is required.`)
      const picked = rec.tables.filter((t) => names.includes(`${t.sourceSchema}.${t.sourceTable}`))
      if (picked.length === 0) throw problem('not_found', 'The mirror has none of these tables.')
      for (const t of picked) {
        t.state = 'snapshotting'
        t.rowsCopied = 0
      }
      const t = taskFor(c, rec, 'cdc.snapshot.table', ['empty', 'copy'], () => {
        for (const x of picked) {
          x.state = 'mirrored'
          x.rowsCopied = 1200
          x.rowsApplied = 1200
          x.skippedEvents = 0
          x.blockedCode = null
        }
        settle(rec)
        if (rec.m.state === 'paused' && !rec.tables.some((x) => x.state === 'blocked'))
          rec.m.state = 'streaming'
        journal(st, rec, 'resnapshot_done', null, { tables: names })
      })
      return accepted(t)
    },
    listCdcMirrorTables: (c) => ok({ items: mirrorOf(c, on(c)).tables.map((t) => ({ ...t })) }),
    retryCdcTable: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const t = tableOf(c, rec)
      if (t.skippedEvents > 0)
        throw problem('resnapshot_required', 'The table skipped events: copy it again.')
      t.state = 'mirrored'
      t.blockedCode = null
      t.lastCode = null
      settle(rec)
      journal(st, rec, 'table_retried', `${t.sourceSchema}.${t.sourceTable}`)
      return ok({ ...t })
    },
    excludeCdcTable: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const t = tableOf(c, rec)
      t.state = 'excluded'
      t.blockedCode = null
      settle(rec)
      journal(st, rec, 'table_excluded', `${t.sourceSchema}.${t.sourceTable}`)
      return ok({ ...t })
    },
    applyCdcTruncate: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const t = tableOf(c, rec)
      if (t.state !== 'blocked' || t.blockedCode !== 'truncate_seen')
        throw problem('not_blocked_by_truncate', 'The table is not blocked by a truncate.')
      if (t.skippedEvents > 0)
        throw problem('resnapshot_required', 'The table skipped events: copy it again.')
      t.state = 'mirrored'
      t.blockedCode = null
      t.rowsApplied = 0
      settle(rec)
      journal(st, rec, 'truncate_applied', `${t.sourceSchema}.${t.sourceTable}`, { by: who(c) })
      return ok({ ...t })
    },
    listCdcMirrorEvents: (c) => {
      const rec = mirrorOf(c, on(c))
      const limit = Math.max(1, Number(c.url.searchParams.get('limit') ?? 50))
      const from = Number(c.url.searchParams.get('cursor') ?? 0)
      const items = rec.events.slice(from, from + limit)
      const next = from + limit < rec.events.length ? String(from + limit) : null
      return ok({ items, nextCursor: next })
    },
    repairCdcMirrorGuard: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      if (body<S['CdcConfirm']>(c).confirm !== 'repair the guard')
        throw validationFailed([
          { field: '/confirm', message: 'must be the text "repair the guard"' },
        ])
      const t = taskFor(c, rec, 'cdc.guard.repair', ['remake the guard'], () => {
        rec.guard = 'ok'
        journal(st, rec, 'guard_repaired')
      })
      return accepted(t)
    },
    resumeCdcMirrorAfterRestore: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const src = st.sources.find((x) => x.sourceId === rec.m.sourceId)!
      if (src.kind === 'postgres')
        throw problem(
          'restore_unsafe',
          'A PostgreSQL source loses its slot at a restore: copy the tables again.',
        )
      const t = taskFor(
        c,
        rec,
        'cdc.resumeAfterRestore',
        ['check the position', 'continue'],
        () => {
          if (rec.m.state === 'paused') rec.m.state = 'streaming'
        },
      )
      return accepted(t)
    },
    releaseCdcMirrorTables: (c) => {
      const st = on(c)
      const b = body<S['CdcRelease']>(c)
      if (b.confirm !== 'release the tables')
        throw validationFailed([
          { field: '/confirm', message: 'must be the text "release the tables"' },
        ])
      const rec = st.mirrors[0]
      const t = createTask(c.s, {
        kind: 'cdc.release',
        subject: { type: 'cdc', id: rec ? String(rec.m.mirrorId) : '0' },
        steps: ['remove the guard'],
        apply: () => {},
      })
      return accepted(t)
    },
    listCdcServers: (c) => {
      on(c)
      return ok({
        items: c.s.servers.map((x) => ({
          serverId: x.id,
          packageVersion: cdcSwitches.packageMissing ? null : '0.5.0',
          runtime: cdcSwitches.packageMissing
            ? null
            : { version: '21.0.5', digest: 'b'.repeat(64) },
          drivers: [
            {
              kind: 'mysql' as const,
              file: 'mysql-connector-j-9.1.0.jar',
              version: '9.1.0',
              digest: 'c'.repeat(64),
            },
          ],
          socket: 'active',
          runners: cdcOf(c.s)
            .mirrors.filter((m) => ACTIVE.includes(m.m.state))
            .map((m) => m.m.mirrorId),
          freeMemoryBytes: 4 * 1024 ** 3,
        })),
      } satisfies S['CdcServerList'])
    },
    confirmCdcDriver: (c) => {
      mirrorOf(c, on(c))
      return noContent()
    },

    // --- the cutover
    planCdcCutover: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      if (rec.m.state !== 'streaming')
        throw problem('cutover_not_ready', 'the mirror is not streaming')
      const bad = rec.tables.find(
        (t) => !['mirrored', 'excluded'].includes(t.state) || t.skippedEvents > 0,
      )
      if (bad)
        throw problem(
          'cutover_not_ready',
          `the table ${bad.sourceSchema}.${bad.sourceTable} is not mirrored`,
        )
      const src = st.sources.find((x) => x.sourceId === rec.m.sourceId)!
      const t = taskFor(
        c,
        rec,
        'cdc.cutover.plan',
        ['read the source', 'read the target', 'plan'],
        () => {
          rec.cutover = {
            mirrorId: rec.m.mirrorId,
            phase: 'plan',
            plan: plan(rec, src),
            planDigest: planDigest(rec, src),
            plannedBy: who(c),
            plannedAt: nowIso(),
            options: null,
            levelTarget: null,
            levelReached: null,
            proofAt: null,
            verification: null,
            confirmedBy: null,
            confirmedAt: null,
            finishedAt: null,
            lastCode: null,
          }
        },
      )
      return accepted(t)
    },
    getCdcCutover: (c) => {
      const rec = mirrorOf(c, on(c))
      if (!rec.cutover) throw problem('not_found', 'This mirror has no cutover record.')
      return ok(rec.cutover)
    },
    cutoverCdcMirror: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const b = body<S['CdcCutoverRequest']>(c)
      if (b.confirm !== 'the writers of the source are stopped')
        throw validationFailed([
          {
            field: '/confirm',
            message: 'must be the text "the writers of the source are stopped"',
          },
        ])
      if (!['counts', 'keys', 'checksums'].includes(b.verification))
        throw validationFailed([
          { field: '/verification', message: 'must be counts, keys or checksums' },
        ])
      if (rec.m.state !== 'streaming' || !rec.cutover)
        throw problem('cutover_not_ready', 'the mirror has no plan or is not streaming')
      if (b.planDigest !== rec.cutover.planDigest)
        throw problem('plan_stale', 'The plan changed: plan again.')
      if (!c.s.roles.some((r) => r.name === b.owner))
        throw problem('owner_role_invalid', `The role ${b.owner} does not exist.`)
      for (const a of [
        ...requiredCutoverAcks(b.verification),
        ...(cdcPlant.generatedColumn ? ['generated_not_carried:public.orders.total'] : []),
      ])
        if (!(b.acknowledge ?? []).includes(a))
          throw problem('ack_required', `The acknowledgement ${a} is required.`)
      const cut = rec.cutover
      rec.m.state = 'cutover'
      cut.phase = 'level'
      cut.options = {
        verification: b.verification,
        owner: b.owner,
        sequenceMargin: b.sequenceMargin ?? 1000,
      }
      cut.confirmedBy = who(c)
      cut.confirmedAt = nowIso()
      cut.levelTarget = { position: rec.m.position }
      const t = taskFor(
        c,
        rec,
        'cdc.cutover',
        ['level', 'verify', 'sequences', 'foreign keys'],
        () => {
          cut.levelReached = { position: rec.m.position, quietSeconds: 30 }
          cut.proofAt = nowIso()
          cut.verification = {
            tables: rec.tables
              .filter((x) => x.state === 'mirrored')
              .map((x) => ({
                name: `${x.sourceSchema}.${x.sourceTable}`,
                level: b.verification,
                sourceCount: x.rowsApplied,
                targetCount: x.rowsApplied,
                result: 'equal',
              })),
          }
          cut.phase = 'ready'
          cut.lastCode = null
          journal(st, rec, 'cutover_verified')
        },
        cdcPlant.cutoverFail
          ? {
              failWith:
                cdcPlant.cutoverFail === 'writers_active'
                  ? 'cutover_not_level: writers_active on public.orders'
                  : 'verification_failed: public.orders',
              onFail: () => {
                cut.lastCode = cdcPlant.cutoverFail
                cut.phase = cdcPlant.cutoverFail === 'writers_active' ? 'level' : 'failed'
              },
            }
          : {},
      )
      return accepted(t)
    },
    finishCdcMirror: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      const b = body<S['CdcFinishRequest']>(c)
      if (b.confirm !== 'finish the mirror: this cannot be undone')
        throw validationFailed([
          {
            field: '/confirm',
            message: 'must be the text "finish the mirror: this cannot be undone"',
          },
        ])
      if (rec.m.state !== 'cutover' || rec.cutover?.phase !== 'ready')
        throw problem('cutover_not_ready', 'the mirror is not in a cutover with the report ready')
      if (!c.s.roles.some((r) => r.name === b.owner))
        throw problem('owner_role_invalid', `The role ${b.owner} does not exist.`)
      const cut = rec.cutover
      rec.m.state = 'finishing'
      cut.phase = 'finishing'
      const t = taskFor(c, rec, 'cdc.finish', ['re-proof', 'commit', 'remove the guard'], () => {
        rec.m.state = 'finished'
        rec.m.stoppedAt = nowIso()
        cut.phase = 'finished'
        cut.finishedAt = nowIso()
        for (const x of rec.tables) if (x.state === 'mirrored') x.state = 'released'
        journal(st, rec, 'finished', null, { owner: b.owner })
      })
      return accepted(t)
    },
    cancelCdcCutover: (c) => {
      const st = on(c)
      const rec = mirrorOf(c, st)
      if (['finishing', 'finished'].includes(rec.m.state))
        throw problem('finish_committed', 'The finish is committed.')
      if (rec.m.state !== 'cutover' || !rec.cutover)
        throw problem('conflict', 'The mirror has no open cutover.')
      const cut = rec.cutover
      const t = taskFor(
        c,
        rec,
        'cdc.cutover.cancel',
        ['stop the cutover', 'remove what it made'],
        () => {
          rec.m.state = 'streaming'
          cut.phase = 'cancelled'
          journal(st, rec, 'cutover_cancelled')
        },
      )
      return accepted(t)
    },
  }
}

/** For tests: puts a table of a mirror in the state of a truncate that the source made and that the mirror blocked on. */
export function plantTruncate(s: MockState, mirrorId: number, schema: string, table: string): void {
  const st = cdcOf(s)
  const rec = st.mirrors.find((x) => x.m.mirrorId === mirrorId)
  const t = rec?.tables.find((x) => x.sourceSchema === schema && x.sourceTable === table)
  if (!rec || !t) throw new Error('no such table')
  t.state = 'blocked'
  t.blockedCode = 'truncate_seen'
  rec.before = rec.m.state === 'paused' ? rec.before : rec.m.state
  rec.m.state = 'paused'
  rec.m.stateDetail = 'table_blocked'
  journal(st, rec, 'table_blocked', `${schema}.${table}`, { code: 'truncate_seen' })
}

/** For tests: the guard of a mirror is found broken (the journal says so). */
export function plantGuardBroken(s: MockState, mirrorId: number): void {
  const st = cdcOf(s)
  const rec = st.mirrors.find((x) => x.m.mirrorId === mirrorId)
  if (!rec) throw new Error('no such mirror')
  rec.guard = 'broken'
  journal(st, rec, 'guard_broken', null, { what: 'trigger missing' })
}

/** For tests: switches mirroring on and puts a source and a mirror (with the tables named) into the state of the mock. */
export function seedMirror(
  s: MockState,
  o: {
    name?: string
    kind?: S['CdcSourceKind']
    state?: S['CdcMirrorState']
    onTruncate?: S['CdcTruncateMode']
    tables?: { schema: string; table: string; kind?: S['CdcTableKind']; state?: Table['state'] }[]
  } = {},
): { mirrorId: number; sourceId: number } {
  const st = cdcOf(s)
  if (s.settings.cdc) s.settings.cdc.enabled = true
  const kind = o.kind ?? 'postgres'
  const now = nowIso()
  const src: S['CdcSource'] = {
    sourceId: st.nextSource++,
    name: `${kind}-source`,
    kind,
    host: 'db.example.org',
    port: 5432,
    databaseName: 'shop',
    container: null,
    instance: null,
    userName: 'mirror',
    sslmode: 'verify-full',
    caDigest: null,
    hasPassword: true,
    createdBy: 'admin',
    createdAt: now,
    lastTest: null,
  }
  st.sources.push(src)
  const state = o.state ?? 'streaming'
  const rec: MirrorRec = {
    m: {
      mirrorId: st.nextMirror++,
      name: o.name ?? 'shop-copy',
      sourceId: src.sourceId,
      databaseName: 'shop',
      state,
      stateDetail: null,
      nameCase: 'lower',
      onTruncate: o.onTruncate ?? 'block',
      onBlockedTable: 'pause',
      snapshotMode: 'auto',
      options: { truncateReported: !NO_TRUNCATE.includes(kind) },
      lagSeconds: 1.5,
      position: '0/16B3748',
      tables: { total: 0, byState: {} },
      createdBy: 'admin',
      createdAt: now,
      updatedAt: now,
      startedAt: now,
      stoppedAt: null,
    },
    tables: (o.tables ?? [{ schema: 'public', table: 'orders' }]).map((t) => ({
      sourceSchema: t.schema,
      sourceTable: t.table,
      targetSchema: t.schema,
      targetTable: t.table,
      kind: t.kind ?? 'local',
      state: t.state ?? 'mirrored',
      insertOnly: false,
      blockedCode: null,
      skippedEvents: 0,
      onTruncate: 'inherit',
      rowsCopied: 1200,
      rowsApplied: 1200,
      lastCode: null,
    })),
    events: [],
    guard: 'ok',
    cutover: null,
    before: 'streaming',
  }
  st.mirrors.push(rec)
  return { mirrorId: rec.m.mirrorId, sourceId: src.sourceId }
}
