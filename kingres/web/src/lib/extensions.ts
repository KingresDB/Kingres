// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The rules of the extension console (contract 0.35.0, phase 15), as pure functions so that tests and mutants can reach them
// without a page: which feature is locked by which extension and the words for it, whether a switch can be used and why not,
// whether a plan needs a confirmation, and the order in which instances restart for a change of the preload list.
// The console is never the guard. The SQL level (`KE006`, `KE007`, `KE008`) and `kingresd` refuse the same actions; what is
// decided here only keeps a person from trying what will be refused, and says why.
import type {
  DatabaseExtensionCatalogueEntry,
  DatabaseFeatureSet,
  ExtensionSwitchPlan,
  FeatureName,
  OtherExtensionConflict,
  PreloadRestartPlan,
  PreloadRestartStep,
  SwitchBlocker,
} from '@/api/types'

/** The words for a feature in a sentence about a database ("Distribute table" is the action, this is the feature). */
export const FEATURE_LABEL: Record<FeatureName, string> = {
  sharding: 'Distributed tables',
  moves: 'Bucket moves and rebalance',
  timepart: 'Time partitions',
  columnar: 'Columnar storage',
  ledger: 'Ledger',
  sketch: 'Approximate aggregates',
  pushdown: 'Pushdown of extension objects',
}

/** The features a console action needs, by the contract's operation (the table of "Refusal while locked" of the design). */
export const FEATURE_OF_ACTION = {
  distributeTable: 'sharding',
  distributeSchema: 'sharding',
  moveSchema: 'moves',
  splitBucket: 'moves',
  enableTableLedger: 'ledger',
  setTableStorage: 'columnar',
  setPartitionStorage: 'columnar',
  putPartitionPolicy: 'timepart',
  configureApproximateAggregates: 'sketch',
} as const satisfies Record<string, FeatureName>

export type LockedAction = keyof typeof FEATURE_OF_ACTION

/** A feature that an installed extension locks in a database. */
export interface FeatureLock {
  feature: FeatureName
  extension: string
  /** The registry's reason, or an empty text. */
  reason: string
}

/** The lock on a feature, or null when it is free, in use (not locked), unknown or the set is not known. */
export function featureLock(
  set: DatabaseFeatureSet | undefined | null,
  feature: FeatureName,
): FeatureLock | null {
  const f = set?.features.find((x) => x.feature === feature)
  if (!f || f.state !== 'locked' || !f.lockedBy) return null
  return { feature, extension: f.lockedBy, reason: f.lockReason ?? '' }
}

/** Every lock of a feature set, in the order of the answer. */
export function featureLocks(set: DatabaseFeatureSet | undefined | null): FeatureLock[] {
  const out: FeatureLock[] = []
  for (const f of set?.features ?? []) {
    const lock = featureLock(set, f.feature)
    if (lock) out.push(lock)
  }
  return out
}

/** The reason shown next to a disabled action: the extension is named, with the remedy. Empty when there is no lock. */
export function lockText(lock: FeatureLock | null): string {
  if (!lock) return ''
  const why = lock.reason.trim() === '' ? '' : ` ${lock.reason.trim().replace(/[.]*$/, '')}.`
  return `Locked by ${lock.extension} in this database.${why} Switch ${lock.extension} off in the Extensions tab to use it again.`
}

/** True when the use of a feature could not be read on every server (`state: unknown`): it is not known to be free. */
export function featureUnknown(
  set: DatabaseFeatureSet | undefined | null,
  feature: FeatureName,
): boolean {
  return set?.features.find((x) => x.feature === feature)?.state === 'unknown'
}

/** The features whose use could not be checked on every server, in the order of the answer. */
export function unknownFeatures(set: DatabaseFeatureSet | undefined | null): FeatureName[] {
  return (set?.features ?? []).filter((f) => f.state === 'unknown').map((f) => f.feature)
}

/** The words for a feature whose use is not known: nothing that depends on it is offered until every server answers. */
export function unknownText(feature: FeatureName): string {
  return `Could not be checked on every server: whether ${FEATURE_LABEL[feature].toLowerCase()} are in use is not known. Try again when every server answers.`
}

/** The text next to an action whose feature could not be checked (empty text: the use is known). */
export function actionUnknownText(
  set: DatabaseFeatureSet | undefined | null,
  action: LockedAction,
): string {
  const feature = FEATURE_OF_ACTION[action]
  return featureUnknown(set, feature) ? unknownText(feature) : ''
}

/**
 * The reason shown next to a disabled action: the lock (the extension is named), or "could not be checked" when the use of the
 * feature is unknown. An action is never offered for a feature that is unknown. Empty text: free to use.
 */
export function actionLockText(
  set: DatabaseFeatureSet | undefined | null,
  action: LockedAction,
): string {
  return lockText(featureLock(set, FEATURE_OF_ACTION[action])) || actionUnknownText(set, action)
}

/** A blocker that says a check could not be made (contract `notChecked`): it blocks, nothing is allowed that was not checked. */
export const isNotChecked = (b: { code: string }): boolean => b.code === 'notChecked'

/** The KingresDB component that a refused extension overlaps (the contract's `overlaps`), in words. */
export const OVERLAP_LABEL: Record<string, string> = {
  sharding: 'sharding (kingres_shard)',
  timePartitioning: 'time partitions (kingres_timepart)',
  ledger: 'the ledger (kingres_ledger)',
  columnar: 'columnar storage (kingres_columnar)',
  sketches: 'approximate aggregates (kingres_sketch)',
  failover: 'failover',
}

/** What a switch of the catalogue shows and does. */
export interface SwitchView {
  on: boolean
  /** The registry refuses the extension (it overlaps something KingresDB provides): the switch is shown, disabled, with the reason. */
  refused: boolean
  /** The switch cannot be used now; the blockers say why and what to do. */
  disabled: boolean
  blockers: SwitchBlocker[]
  /**
   * The only thing in the way of turning it on is a preload library that is not loaded everywhere yet. The switch stays usable:
   * it opens the plan, whose first step is "Add the library (restart needed)"; the extension is turned on afterwards.
   */
  libraryStep: boolean
}

/**
 * The state of the switch of one catalogue entry. A refused entry shows its switch disabled, with the registry's reason. An installed extension can be turned off only
 * when `canTurnOff` (nothing depends on it, and there is no cascade); one that is not installed can be turned on only when
 * `canTurnOn`. The contract names the blockers; a switch that cannot be used and has none gets a general one, so that it is
 * never disabled without a reason.
 */
export function switchView(entry: DatabaseExtensionCatalogueEntry): SwitchView {
  const on = entry.installed
  const refused = entry.status === 'refused'
  const allowed = on ? entry.switch.canTurnOff : entry.switch.canTurnOn
  const libraryStep =
    !on &&
    !refused &&
    !allowed &&
    entry.switch.blockers.length > 0 &&
    entry.switch.blockers.every((b) => b.code === 'libraryNotPreloaded')
  const disabled = (refused || !allowed) && !libraryStep
  let blockers = entry.switch.blockers
  if (disabled && blockers.length === 0) {
    blockers = [
      {
        code: 'unknown',
        reason: refused
          ? (entry.reason ??
            'The registry refuses this extension: KingresDB already provides what it does.')
          : on
            ? 'The server does not allow this extension to be turned off now.'
            : 'The server does not allow this extension to be turned on now.',
        remedy: 'Read the server answer for the reason, or try again later.',
        count: 0,
        objects: [],
      },
    ]
  }
  return { on, refused, disabled, blockers, libraryStep }
}

/** The words for the state of an entry's chip. */
export const CHIP_LABEL = {
  green: 'Compatible',
  amber: 'Works with limits',
  red: 'Conflicts',
} as const
export const CHIP_ICON = { green: '✓', amber: '▲', red: '✖' } as const
export const CHIP_TONE = { green: 'ok', amber: 'warn', red: 'danger' } as const

/**
 * Whether a plan needs the person's confirmation before it is applied: turning off drops objects of the extension; a plan
 * that locks features changes what the database can do; a restart plan with steps restarts instances. A plain turning on
 * of an extension that locks nothing and restarts nothing does not.
 */
export function needsConfirmation(plan: ExtensionSwitchPlan): boolean {
  if (plan.state === 'off') return true
  if (plan.locksApplied.length > 0) return true
  const restart = plan.restartPlan
  return restart !== null && restart.direction !== 'none' && restart.steps.length > 0
}

/** The restart steps in the order the design requires for the direction. Anything else than `add` or `remove` restarts nothing. */
export function orderRestartSteps(
  plan: PreloadRestartPlan | null | undefined,
): PreloadRestartStep[] {
  if (!plan || plan.direction === 'none') return []
  const adding = plan.direction === 'add'
  const key = (s: PreloadRestartStep): [number, number, number] =>
    adding
      ? [s.shardGroupId === 0 ? 1 : 0, s.role === 'standby' ? 0 : 1, s.shardGroupId]
      : [s.role === 'primary' ? 0 : 1, s.shardGroupId === 0 ? 1 : 0, s.shardGroupId]
  return plan.steps
    .map((s, i) => ({ s, i, k: key(s) }))
    .sort((a, b) => a.k[0] - b.k[0] || a.k[1] - b.k[1] || a.k[2] - b.k[2] || a.i - b.i)
    .map((x) => x.s)
}

/** The words that say which end goes first. */
export function restartOrderText(plan: PreloadRestartPlan | null | undefined): string {
  if (!plan || plan.direction === 'none') return 'No instance restarts.'
  return plan.direction === 'add'
    ? 'Standbys restart first, then primaries, the map group last, one server at a time in each group.'
    : 'Primaries restart first, then standbys, one server at a time in each group.'
}

/** The restarts that are an outage (a primary of a group that has no standby). */
export function outageSteps(plan: PreloadRestartPlan | null | undefined): PreloadRestartStep[] {
  return orderRestartSteps(plan).filter((s) => s.outage)
}

/** The explanation of a blocker for a person: its reason, the remedy and, when the server names objects, how many more there are. */
export function blockerLines(b: SwitchBlocker): { reason: string; remedy: string; more: number } {
  return { reason: b.reason, remedy: b.remedy, more: Math.max(0, b.count - b.objects.length) }
}

/** Where a blocker about a feature in use leads: the tables of the database, filtered to what the blocker names. */
export function blockerTarget(b: SwitchBlocker): 'tables' | null {
  return b.code === 'featureInUse' && b.objects.length > 0 ? 'tables' : null
}

/** "12 distributed tables" for the in-use count of a feature, or the plain count of objects. */
export function countWords(count: number, singular: string, plural: string): string {
  return `${count} ${count === 1 ? singular : plural}`
}

/** The servers of an entry that do not have the package (or have another version). */
export function lackingServers(entry: DatabaseExtensionCatalogueEntry): string[] {
  return entry.servers
    .filter((s) => !s.available || s.digestState === 'mismatch')
    .map((s) => s.serverId)
}

/** True when every server has the files (and the digest agrees where it is known). */
export function onEveryServer(entry: DatabaseExtensionCatalogueEntry): boolean {
  return entry.servers.length > 0 && lackingServers(entry).length === 0
}

/** A newer version than the installed one has been tested. */
export function hasNewerTested(entry: DatabaseExtensionCatalogueEntry): boolean {
  return entry.installed && entry.targetVersion !== null && entry.targetVersion !== entry.version
}

/** What the digest check says about the files of an extension (the contract's `digestState`). */
export type DigestState = 'match' | 'mismatch' | 'missing' | 'notApplicable' | 'unknown'

export const DIGEST_TONE: Record<DigestState, string> = {
  match: 'ok',
  mismatch: 'warn',
  missing: 'danger',
  notApplicable: 'neutral',
  unknown: 'neutral',
}
export const DIGEST_ICON: Record<DigestState, string> = {
  match: '✓',
  mismatch: '▲',
  missing: '✖',
  notApplicable: '-',
  unknown: '-',
}

export const DIGEST_LABEL: Record<DigestState, string> = {
  match: 'Verified',
  mismatch: 'Files changed',
  missing: 'Files missing',
  notApplicable: 'No files to check',
  unknown: 'Not checked',
}

/**
 * The worst state of a list: `missing`, then `mismatch`, then `unknown` win over `match`; `notApplicable` only when every one is.
 * An empty list is `unknown`: nothing was checked.
 */
export function worstDigest(states: readonly DigestState[]): DigestState {
  if (states.length === 0) return 'unknown'
  for (const bad of ['missing', 'mismatch', 'unknown'] as const)
    if (states.includes(bad)) return bad
  return states.every((s) => s === 'notApplicable') ? 'notApplicable' : 'match'
}

/** The state of an entry of the catalogue: the server's own worst-of answer over its servers. */
export function entryDigest(entry: DatabaseExtensionCatalogueEntry): DigestState {
  return entry.digestState
}

/** The alert kinds of extension management (contract 0.35.0): raised and cleared by the manager leader. */
export const EXTENSION_ALERT_KINDS = [
  'extensionDiffers',
  'extensionUnmanaged',
  'preloadDiffers',
] as const
export type ExtensionAlertKind = (typeof EXTENSION_ALERT_KINDS)[number]

/** How many of the given alerts are of each extension kind. */
export function countByKind(
  alerts: readonly { kind: string }[],
): Record<ExtensionAlertKind, number> {
  const out: Record<ExtensionAlertKind, number> = {
    extensionDiffers: 0,
    extensionUnmanaged: 0,
    preloadDiffers: 0,
  }
  for (const a of alerts)
    if ((EXTENSION_ALERT_KINDS as readonly string[]).includes(a.kind))
      out[a.kind as ExtensionAlertKind] += 1
  return out
}

/** The conflicts of an extension with other extensions of the registry (contract 0.45.0), split by whether the other one is installed in this database. */
export interface ConflictSplit {
  /** The other extension is installed in the same database: the warning is shown before the switch. */
  installed: OtherExtensionConflict[]
  /** The other extension is not installed here: a warning line under the summary. */
  others: OtherExtensionConflict[]
}

/** The names of the entries of a database's catalogue that are installed in it. */
export function installedNames(items: readonly DatabaseExtensionCatalogueEntry[]): Set<string> {
  return new Set(items.filter((e) => e.installed).map((e) => e.name))
}

/** Splits the conflicts of one extension by the extensions that are installed in the database (an empty set for the cluster page). */
export function splitConflicts(
  conflicts: readonly OtherExtensionConflict[],
  installed: ReadonlySet<string>,
): ConflictSplit {
  return {
    installed: conflicts.filter((c) => installed.has(c.name)),
    others: conflicts.filter((c) => !installed.has(c.name)),
  }
}
