// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Mirrors (phase 25, contract 0.56.0): the words the console must say exactly (the confirmation texts that the server requires, the note about a
// reference table), what the members of the records that the contract leaves open (`options`, `plan`, `verification`) are read as, and the
// small decisions that several parts of the console share.
import type { CdcCutover, CdcEvent, CdcMirror, CdcSource, CdcSourceKind } from '@/api/types'

/** The confirmation texts of the server (`handlers_cdc.go`); the console shows each one and sends exactly it. */
export const CDC_CONFIRM = {
  stop: 'stop the mirror',
  resnapshot: 'copy the tables again',
  repair: 'repair the guard',
  release: 'release the tables',
  cutover: 'the writers of the source are stopped',
  finish: 'finish the mirror: this cannot be undone',
} as const

/** Decision P25-16: said wherever a reference table of a mirror is shown. */
export const REFERENCE_TABLE_NOTE =
  'A reference table is protected only by its privileges: no trigger can be made on it. Do not grant write privileges on it to any role and do not make a role a member of pg_write_all_data; the cluster raises the alert "A mirrored reference table can be written by a role" when one can.'

/** The six kinds of source with the versions that the design supports (section 9). */
export const SOURCE_KINDS: {
  kind: CdcSourceKind
  label: string
  versions: string
  port: number
}[] = [
  { kind: 'postgres', label: 'PostgreSQL', versions: '15 to 19', port: 5432 },
  { kind: 'mysql', label: 'MySQL', versions: '8.0 and 8.4', port: 3306 },
  { kind: 'mariadb', label: 'MariaDB', versions: '10.6 to 11.8', port: 3306 },
  { kind: 'sqlserver', label: 'SQL Server', versions: '2017 to 2025 (not Express)', port: 1433 },
  { kind: 'oracle', label: 'Oracle', versions: '19c, 21c and 23ai', port: 1521 },
  { kind: 'db2', label: 'DB2 (LUW)', versions: '11.5 and later', port: 50000 },
]
export const kindLabel = (kind: string): string =>
  SOURCE_KINDS.find((k) => k.kind === kind)?.label ?? kind

/** The states in which the mirror holds something on the cluster and on the source, so that its settings and its source cannot be removed. */
export const ACTIVE_STATES = [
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
/** The states in which `updateCdcMirrorSettings` is accepted (design section 6). */
export const SETTINGS_STATES = ['snapshotting', 'streaming', 'degraded', 'paused', 'cutover']
/** The states that change by themselves, so that the console reads the mirror again soon. */
export const MOVING_STATES = ['preflight', 'preparing', 'snapshotting', 'stopping', 'finishing']

/**
 * Whether the connector of the source reports a truncate. The record may say so (`options.truncateReported`); without it the console
 * assumes that SQL Server, Oracle and DB2 do not (a truncate of a SQL Server table that is captured is refused; the other two are
 * not verified against a running connector). A source that reports none has no use for the setting `onTruncate`.
 */
export function truncatesReported(
  mirror: Pick<CdcMirror, 'options'>,
  source: CdcSource | undefined,
): boolean {
  const said = mirror.options.truncateReported
  if (typeof said === 'boolean') return said
  return !(source && ['sqlserver', 'oracle', 'db2'].includes(source.kind))
}

/** What each value of the truncate setting does, in plain words (design section 6, E4). */
export const TRUNCATE_EXPLAIN = {
  block:
    'Block: a truncate on the source blocks that table and pauses the whole mirror until you decide. A routine reload of a source table (a truncate and a refill) pauses the mirror every time.',
  apply:
    'Apply: the mirror follows the source. A truncate is applied to the copy in the same transaction, so an accidental truncate on the source empties the copy too (it is in the journal).',
  inherit: 'Inherit: this table does what the whole mirror does.',
} as const

/** The heartbeat table of a Db2 mirror (design decision P25-19): SCHEMA.TABLE in upper case, as the server checks it. */
export const HEARTBEAT_TABLE_RE = /^[A-Z][A-Z0-9_$#]{0,127}\.[A-Z][A-Z0-9_$#]{0,127}$/

/** The statements that the administrator of a Db2 source runs for the heartbeat table (the report of the preflight carries the same): make it, seed its row, register capture, let the connector's user update it. */
export function heartbeatStatements(table: string): string[] {
  const [schema, name] = table.split('.')
  return [
    `CREATE TABLE ${table} (ID INTEGER NOT NULL PRIMARY KEY, TS TIMESTAMP NOT NULL);`,
    `INSERT INTO ${table} (ID, TS) VALUES (1, CURRENT TIMESTAMP);`,
    `CALL ASNCDC.ADDTABLE('${schema}', '${name}'); VALUES ASNCDC.ASNCDCSERVICES('reinit', 'asncdc');`,
    `GRANT SELECT, UPDATE ON ${table} TO USER <the connector user>;`,
  ]
}

export interface PreflightItem {
  code: string
  text: string
  statements: string[]
}
export interface PreflightReport {
  digest: string
  blockers: PreflightItem[]
  acknowledgements: PreflightItem[]
  notes: string[]
  estimates: { copyBytes: number | null; seconds: number | null }
}

const asList = (v: unknown): unknown[] => (Array.isArray(v) ? v : [])
const asText = (v: unknown): string => (typeof v === 'string' ? v : '')
function readItems(v: unknown): PreflightItem[] {
  return asList(v).map((x) => {
    const o = (x ?? {}) as Record<string, unknown>
    return {
      code: asText(o.code),
      text: asText(o.text ?? o.message),
      statements: asList(o.statements).map(asText),
    }
  })
}

/** The report of the preflight as the mirror record holds it (the `preflight` field of the record; older records held it in `options.preflight`), or null while there has been none. */
export function readPreflight(
  mirror: Pick<CdcMirror, 'options' | 'preflight'>,
): PreflightReport | null {
  const p = (mirror.preflight ?? mirror.options.preflight) as Record<string, unknown> | undefined
  if (!p || typeof p.digest !== 'string') return null
  if (Array.isArray(p.items) && !Array.isArray(p.blockers)) return readItemsReport(p, p.digest)
  const est = (p.estimates ?? {}) as Record<string, unknown>
  return {
    digest: p.digest,
    blockers: readItems(p.blockers),
    acknowledgements: readItems(p.acknowledgements),
    notes: asList(p.notes).map(asText),
    estimates: {
      copyBytes: typeof est.copyBytes === 'number' ? est.copyBytes : null,
      seconds: typeof est.seconds === 'number' ? est.seconds : null,
    },
  }
}

export interface CutoverPlan {
  tables: {
    name: string
    excluded: boolean
    verify: string
    cannotSee: string
    estimatedBytes: number
  }[]
  sequences: {
    name: string
    disposition: string
    value: number | null
    reason: string
    needsAck: string
  }[]
  foreignKeys: { name: string; disposition: string; needsAck: string }[]
  columnDefaults: { table: string; column: string; expression: string }[]
  /** False for a plan of an older release, which says nothing about the column defaults. */
  defaultsPlanned: boolean
  /** Generated columns whose values do not reach the target; each needs its acknowledgement at every level. */
  generatedNotCarried: { table: string; column: string; reason: string }[]
  /** False for a plan of an older release, which did not look for them. */
  generatedPlanned: boolean
  notCarried: string[]
  byQuietWindow: boolean
  quietSeconds: number
  sequenceMargin: number
  owner: string
  writersHowTo: string[]
}

/** The plan as the cutover record holds it (the shape of `cdccutover.Plan` in the control plane). */
export function readPlan(cutover: Pick<CdcCutover, 'plan'>): CutoverPlan {
  const p = cutover.plan as Record<string, unknown>
  const obj = (x: unknown): Record<string, unknown> => (x ?? {}) as Record<string, unknown>
  return {
    tables: asList(p.tables).map((x) => ({
      name: asText(obj(x).name),
      excluded: obj(x).excluded === true,
      verify: asText(obj(x).verify),
      cannotSee: asText(obj(x).cannotSee),
      estimatedBytes:
        typeof obj(x).estimatedBytes === 'number' ? (obj(x).estimatedBytes as number) : 0,
    })),
    sequences: asList(p.sequences).map((x) => ({
      name: asText(obj(x).name),
      disposition: asText(obj(x).disposition),
      value: typeof obj(x).value === 'number' ? (obj(x).value as number) : null,
      reason: asText(obj(x).reason),
      needsAck: asText(obj(x).needsAck),
    })),
    foreignKeys: asList(p.foreignKeys).map((x) => ({
      name: asText(obj(x).name),
      disposition: asText(obj(x).disposition),
      needsAck: asText(obj(x).needsAck),
    })),
    columnDefaults: asList(p.columnDefaults).map((x) => ({
      table: asText(obj(x).table),
      column: asText(obj(x).column),
      expression: asText(obj(x).expression),
    })),
    defaultsPlanned: p.defaultsPlanned === true,
    generatedNotCarried: asList(p.generatedNotCarried).map((x) => ({
      table: asText(obj(x).table),
      column: asText(obj(x).column),
      reason: asText(obj(x).reason),
    })),
    generatedPlanned: p.generatedPlanned === true,
    notCarried: asList(p.notCarried).map(asText),
    byQuietWindow: p.byQuietWindow === true,
    quietSeconds: typeof p.quietSeconds === 'number' ? p.quietSeconds : 0,
    sequenceMargin: typeof p.sequenceMargin === 'number' ? p.sequenceMargin : 0,
    owner: asText(p.owner),
    writersHowTo: asList(p.writersHowTo).map(asText),
  }
}

/** The result per table of the verification, as the cutover record holds it (never a value of a row). */
export function readVerification(cutover: Pick<CdcCutover, 'verification'>): {
  name: string
  level: string
  sourceCount: number | null
  targetCount: number | null
  result: string
}[] {
  const v = (cutover.verification ?? {}) as Record<string, unknown>
  return asList(v.tables).map((x) => {
    const o = (x ?? {}) as Record<string, unknown>
    return {
      name: asText(o.name),
      level: asText(o.level),
      sourceCount: typeof o.sourceCount === 'number' ? o.sourceCount : null,
      targetCount: typeof o.targetCount === 'number' ? o.targetCount : null,
      result: asText(o.result),
    }
  })
}

/** Who changed the truncate settings last and when: the newest entry `settings_changed` of the journal (the server writes it with `by`). */
export function lastSettingsChange(events: CdcEvent[]): { by: string | null; at: string } | null {
  const e = events.find((x) => x.code === 'settings_changed')
  if (!e) return null
  const by = (e.detail as { by?: unknown } | null)?.by
  return { by: typeof by === 'string' && by ? by : null, at: e.at }
}

/** The state of the write guard as the journal tells it: broken since the last `guard_broken` unless a repair came after it. */
export function guardState(events: CdcEvent[]): { broken: boolean; at: string | null } {
  const e = events.find((x) => x.code === 'guard_broken' || x.code === 'guard_repaired')
  return e?.code === 'guard_broken'
    ? { broken: true, at: e.at }
    : { broken: false, at: e?.at ?? null }
}

/**
 * The report as the server writes it: one list of `items`, each with an id, a severity (blocker, acknowledge or note), a subject and a text. The code of an
 * acknowledgement is the one the start names (the id, with the subject after a colon when the id has none).
 */
function readItemsReport(p: Record<string, unknown>, digest: string): PreflightReport {
  const items = asList(p.items).map((x) => (x ?? {}) as Record<string, unknown>)
  const code = (o: Record<string, unknown>): string => {
    const id = asText(o.id)
    const subject = asText(o.subject)
    if (id === 'insert_only') return `insert_only:${subject}`
    return subject && !id.includes(':') ? `${id}:${subject}` : id
  }
  const of = (sev: string): PreflightItem[] =>
    items
      .filter((o) => o.severity === sev)
      .map((o) => ({
        code: sev === 'acknowledge' ? code(o) : asText(o.id),
        text: asText(o.text),
        statements: [],
      }))
  return {
    digest,
    blockers: of('blocker'),
    acknowledgements: of('acknowledge'),
    notes: items.filter((o) => o.severity === 'note').map((o) => asText(o.text)),
    estimates: { copyBytes: null, seconds: null },
  }
}

/** What a mirror of a source other than PostgreSQL does instead of copying a table again. */
export const NEW_MIRROR_WAY =
  'A mirror of this source cannot copy a table again. Stop the mirror, drop or rename its target tables (a new mirror refuses a table that exists), and create and start a new mirror.'
