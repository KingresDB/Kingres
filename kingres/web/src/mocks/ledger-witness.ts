// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The six operations that contract 0.51.0 added for the witnesses of the ledger, for the mock API: the list with the settings and the
// summary, add, change, remove, the settings and the policy member of a trust file. The answers validate against the schemas of the
// contract. A witness here is public information only (a verifier key); no secret is part of any answer.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { created, noContent, ok, problem } from './http'
import type { Ctx, Handler } from './http'

type S = components['schemas']

interface WitnessState {
  items: S['LedgerWitness'][]
  settings: S['LedgerWitnessSettings']
  next: number
  /** How many times a start of a new epoch succeeded, per database. */
  epochs: Record<string, number>
}

// The state is kept per mock state: `resetMockState` replaces the mock state, so a new one starts empty.
const states = new WeakMap<object, WitnessState>()

function stateOf(c: Ctx): WitnessState {
  const key = c.s as unknown as object
  let w = states.get(key)
  if (!w) {
    w = {
      items: [],
      settings: {
        threshold: 0,
        maxCosignatureAgeSeconds: 86400,
        maxCosignatureSkewSeconds: 300,
        assumedColluding: 0,
      },
      next: 1,
      epochs: {},
    }
    states.set(key, w)
  }
  return w
}

function invalid(items: S['LedgerWitness'][], k: number): boolean {
  const n = items.filter((x) => x.enabled).length
  return k > 0 && (k > n || 2 * k <= n)
}

function summary(w: WitnessState): S['LedgerWitnessSummary'] {
  const enabled = w.items.filter((x) => x.enabled)
  const bad = invalid(w.items, w.settings.threshold)
  return {
    listed: w.items.length,
    enabled: enabled.length,
    independent: enabled.filter((x) => x.independentOfLogOperator).length,
    policyValid: !bad,
    policyError: bad
      ? `the threshold ${w.settings.threshold} of ${enabled.length} witnesses is not more than half`
      : null,
    warnings: [],
    statement:
      'Witnesses run by the operator or by the project are one trust domain with the operator: they show that the mechanism works and do not protect against the operator.',
  }
}

function checkPolicy(items: S['LedgerWitness'][], settings: S['LedgerWitnessSettings']): void {
  if (invalid(items, settings.threshold))
    throw problem(
      'ledger_witness_policy_invalid',
      `The threshold ${settings.threshold} is not more than half of the enabled witnesses.`,
    )
}

export function witnessHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    listLedgerWitnesses: (c) => {
      const w = stateOf(c)
      return ok(structuredClone({ items: w.items, settings: w.settings, summary: summary(w) }))
    },
    addLedgerWitness: (c) => {
      const w = stateOf(c)
      const b = (c.body ?? {}) as S['LedgerWitnessCreate']
      if (w.items.some((x) => x.name === b.name || x.vkey === b.vkey))
        throw problem('already_exists', 'A witness with this name or this key exists.')
      const item: S['LedgerWitness'] = {
        id: w.next++,
        name: b.name,
        submissionUrl: b.submissionUrl,
        monitorUrl: b.monitorUrl ?? null,
        vkey: b.vkey,
        operator: b.operator ?? '',
        independentOfLogOperator: b.independentOfLogOperator ?? false,
        enabled: b.enabled ?? false,
        status: 'never',
        lastCosignedSize: 0,
        lastCosignedAt: null,
        lagSize: 0,
        lastError: null,
        refusal: null,
      }
      if (item.enabled) checkPolicy([...w.items, item], w.settings)
      w.items.push(item)
      return created(structuredClone(item))
    },
    updateLedgerWitness: (c) => {
      const w = stateOf(c)
      const item = w.items.find((x) => x.id === Number(c.params.witnessId))
      if (!item) throw problem('not_found', 'No such witness.')
      const b = (c.body ?? {}) as S['LedgerWitnessUpdate']
      const next = { ...item }
      if (b.name !== undefined) next.name = b.name
      if (b.submissionUrl !== undefined) next.submissionUrl = b.submissionUrl
      if (b.monitorUrl !== undefined) next.monitorUrl = b.monitorUrl === '' ? null : b.monitorUrl
      if (b.operator !== undefined) next.operator = b.operator
      if (b.independentOfLogOperator !== undefined)
        next.independentOfLogOperator = b.independentOfLogOperator
      if (b.enabled !== undefined) next.enabled = b.enabled
      if (next.enabled && !item.enabled)
        checkPolicy(
          w.items.map((x) => (x === item ? next : x)),
          w.settings,
        )
      Object.assign(item, next)
      return ok(structuredClone(item))
    },
    removeLedgerWitness: (c) => {
      const w = stateOf(c)
      const i = w.items.findIndex((x) => x.id === Number(c.params.witnessId))
      if (i < 0) throw problem('not_found', 'No such witness.')
      w.items.splice(i, 1)
      return noContent()
    },
    updateLedgerWitnessSettings: (c) => {
      const w = stateOf(c)
      const b = (c.body ?? {}) as S['LedgerWitnessSettingsUpdate']
      const next: S['LedgerWitnessSettings'] = {
        threshold: b.threshold ?? w.settings.threshold,
        maxCosignatureAgeSeconds: b.maxCosignatureAgeSeconds ?? w.settings.maxCosignatureAgeSeconds,
        maxCosignatureSkewSeconds:
          b.maxCosignatureSkewSeconds ?? w.settings.maxCosignatureSkewSeconds,
        assumedColluding: b.assumedColluding ?? w.settings.assumedColluding,
      }
      checkPolicy(w.items, next)
      w.settings = next
      return ok(structuredClone(next))
    },
    getLedgerAggregateEpoch: (c) => {
      const db = c.params.databaseName ?? ''
      const w = stateOf(c)
      return ok(
        epochView(
          db,
          w.items.some((x) => x.enabled),
          w.epochs[db] ?? 0,
        ),
      )
    },
    startLedgerAggregateEpoch: (c) => {
      const db = c.params.databaseName ?? ''
      const w = stateOf(c)
      const b = (c.body ?? {}) as S['LedgerAggregateEpochRequest']
      if (b.confirm !== db)
        throw problem('validation_failed', 'confirm must equal the database name.')
      const enabled = w.items.filter((x) => x.enabled)
      if (enabled.length === 0)
        throw problem(
          'ledger_epoch_refused',
          'no enabled witness is configured. Nothing was changed.',
        )
      if (b.kind !== 'restore' && b.kind !== 'other')
        throw problem('validation_failed', 'kind must be restore or other.')
      if (!b.reason || b.reason.length > 200)
        throw problem('validation_failed', 'reason is 1 to 200 characters.')
      if (w.settings.threshold === 0 && !b.confirmHead)
        throw problem(
          'ledger_epoch_refused',
          'the policy has no threshold and the head is not confirmed (confirmHead). Nothing was changed.',
        )
      w.epochs[db] = (w.epochs[db] ?? 0) + 1
      const view = epochView(db, true, w.epochs[db])
      return ok({
        ...view,
        epoch: view.epoch,
        closingSize: 7,
        closingRoot: 'ab'.repeat(32),
        accepted: enabled.map((x) => x.name),
        behind: [],
        resent: [],
      })
    },
    abandonLedgerAggregateEpochStart: (c) => {
      const db = c.params.databaseName ?? ''
      const b = (c.body ?? {}) as S['LedgerAggregateEpochAbandonRequest']
      if (b.confirm !== db)
        throw problem('validation_failed', 'confirm must equal the database name.')
      throw problem(
        'ledger_epoch_refused',
        'the start cannot be abandoned: no start is under way. Nothing was changed.',
      )
    },
    resendLedgerAggregateEpochClosing: (c) => {
      const db = c.params.databaseName ?? ''
      const w = stateOf(c)
      return ok({
        ...epochView(
          db,
          w.items.some((x) => x.enabled),
        ),
        accepted: [],
        behind: [],
        resent: [],
      })
    },
    getLedgerWitnessPolicy: (c) => {
      const policy = witnessPolicyOf(c)
      return ok({
        witnessPolicy: policy,
        member: `"witness_policy": ${JSON.stringify(policy, null, 2)}`,
        warnings: [],
        note: 'Put this member into the trust file of an auditor only for witnesses that the auditor has decided to trust.',
      })
    },
  }
}

/**
 * The members of an aggregate view that the witnesses add (contract 0.51.0). The mock has no checkpoint to cosign: every enabled witness
 * counts as having cosigned the one it shows, which is enough to draw the section; nothing is added while no witness is enabled.
 */
export function aggregateWitnesses(
  c: Ctx,
  at: string,
): Pick<S['LedgerAggregate'], 'witnessCosignatures' | 'witnessSummary'> {
  const w = stateOf(c)
  const enabled = w.items.filter((x) => x.enabled)
  if (enabled.length === 0) return {}
  const k = w.settings.threshold
  return {
    witnessCosignatures: enabled.map((x) => ({
      witness: x.name,
      time: at,
      independent: x.independentOfLogOperator,
      valid: true,
    })),
    witnessSummary: {
      listed: enabled.length,
      cosigned: enabled.length,
      counted: k === 0 ? 0 : enabled.length,
      threshold: k,
      independent: enabled.filter((x) => x.independentOfLogOperator).length,
      newest: at,
    },
  }
}

function epochView(db: string, witnessed: boolean, started = 0): S['LedgerAggregateEpoch'] {
  return {
    database: db,
    epoch: 1 + started,
    origin: `ledger.example.test/kingres/a/${'ab'.repeat(32)}`,
    nextEpoch: 2 + started,
    nextOrigin: `ledger.example.test/kingres/a/${'cd'.repeat(32)}`,
    witnessed,
    waiting: false,
    closingSize: null,
    closingRoot: null,
    frozen: false,
    frozenHead: null,
  }
}

/** The value of the member `witness_policy` (the names of its members are those of the trust file); the problem of the server when the threshold is 0. */
export function witnessPolicyOf(c: Ctx): Record<string, unknown> {
  const w = stateOf(c)
  if (w.settings.threshold === 0)
    throw problem('ledger_witness_policy_invalid', 'The threshold is 0: no witness policy is set.')
  return {
    witnesses: w.items
      .filter((x) => x.enabled)
      .map((x) => ({
        name: x.name,
        key: x.vkey,
        operator: x.operator,
        independent_of_log_operator: x.independentOfLogOperator,
      })),
    threshold: w.settings.threshold,
    max_cosignature_age: `${w.settings.maxCosignatureAgeSeconds}s`,
    max_cosignature_skew: `${w.settings.maxCosignatureSkewSeconds}s`,
  }
}
