// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The Witnesses tab of the Ledger page (contract 0.51.0, design phase8-multinode-ledger.md 3.3, 5.1 and 18): the words, the
// states of a witness, the policy numbers and the validation of the forms. Nothing here claims more than the design does: a
// witness that the operator of the cluster (or the project) runs is one trust domain with the operator, and what it shows
// is that the mechanism works.

import type { LedgerWitness, LedgerWitnessSettings, LedgerWitnessSummary } from '@/api/types'
import { formatDateTime } from './format'
import { safeText } from './safe-text'
import type { StatusMeta } from './status'

export const NO_INDEPENDENT_TEXT = 'no independent witness'

export const TRUST_DOMAIN_TEXT =
  'Witnesses that are run by the project, or by the operator of this cluster, are one trust domain with the party they are meant to constrain. They show that the formats, the quorum and freshness rules and the failure handling work. They do not protect against the operator of this cluster.'

export const WITNESS_INTRO_TEXT =
  'A witness is a separate service that follows the aggregate checkpoints, accepts a new one only when it extends the one it saw before, and cosigns it. An auditor whose trust file lists witnesses and a threshold refuses a checkpoint that has fewer valid, recent cosignatures. A witness cannot tell that the data is right; it can show that one history was not replaced by another.'

export const INDEPENDENT_HELP_TEXT =
  'Your own statement, as the auditor who will read the trust file: the witness is run by a party that is not the operator of this cluster. It is not checked by anything, and it is written into the policy member of the trust file.'

export const POLICY_NOTE_TEXT =
  'Only witnesses that an auditor has decided to trust belong in the trust file of that auditor. Copy this member into the trust file yourself; nothing here changes a trust file.'

/** `witnesses: N, independent: M`: N enabled witnesses, M of them stated independent. */
export function summaryLine(s: Pick<LedgerWitnessSummary, 'enabled' | 'independent'>): string {
  return `witnesses: ${s.enabled}, independent: ${s.independent}`
}

/** How many colluding witnesses a split view needs at least: 2k - n. Fewer than this cannot hide a fork. */
export function splitViewNeeds(k: number, n: number): number {
  return 2 * k - n
}

/** The number of colluding witnesses under which no split view is possible: 2k - n - 1 (never below 0). */
export function tolerance(k: number, n: number): number {
  return Math.max(0, 2 * k - n - 1)
}

/** The recommended smallest threshold for n witnesses: floor(2n / 3) + 1. */
export function recommendedThreshold(n: number): number {
  return Math.floor((2 * n) / 3) + 1
}

/** A sentence about the policy: not set, not valid, or k of n with the tolerance. */
export function policyText(
  settings: LedgerWitnessSettings,
  summary: Pick<LedgerWitnessSummary, 'enabled' | 'policyValid' | 'policyError'>,
): string {
  const k = settings.threshold
  const n = summary.enabled
  if (k === 0)
    return 'No threshold is set, so there is no policy. The witnesses are still asked for cosignatures, and an auditor decides what to require.'
  if (!summary.policyValid)
    return `The policy is not valid: ${safeText(summary.policyError ?? 'it would be refused by kingres-verify', 300)}`
  return `A checkpoint needs ${k} of ${n} cosignatures, none older than ${ageText(settings.maxCosignatureAgeSeconds)}. A split view needs at least ${splitViewNeeds(k, n)} colluding witnesses; the policy holds against ${tolerance(k, n)}.`
}

/** A number of seconds as the largest whole unit that shows it exactly. */
export function ageText(seconds: number): string {
  const unit = (v: number, name: string): string => `${v} ${name}${v === 1 ? '' : 's'}`
  if (seconds % 86400 === 0) return unit(seconds / 86400, 'day')
  if (seconds % 3600 === 0) return unit(seconds / 3600, 'hour')
  if (seconds % 60 === 0) return unit(seconds / 60, 'minute')
  return unit(seconds, 'second')
}

const STATUS: Record<string, StatusMeta> = {
  ok: {
    tone: 'ok',
    icon: '✓',
    label: 'Cosigned the newest',
    hint: 'It cosigned the newest checkpoint.',
  },
  lagging: {
    tone: 'warn',
    icon: '▲',
    label: 'Behind',
    hint: 'It cosigned an older checkpoint than the newest one.',
  },
  unreachable: {
    tone: 'warn',
    icon: '▲',
    label: 'Not answering',
    hint: 'Its last request failed. The server asks again with a growing pause.',
  },
  refused: {
    tone: 'danger',
    icon: '✖',
    label: 'Refused',
    hint: 'It refused a checkpoint as not extending what it holds: a fork or a rollback.',
  },
  never: {
    tone: 'neutral',
    icon: '○',
    label: 'Nothing yet',
    hint: 'It has not cosigned a checkpoint.',
  },
}

/** The badge of a witness status; a status this console does not know is shown as sent. */
export function witnessStatusMeta(status: string): StatusMeta {
  return STATUS[status] ?? { tone: 'neutral', icon: '○', label: safeText(status, 40) }
}

/** The time of the newest cosignature of a witness, or a word when it has none. */
export function cosignedText(
  w: Pick<LedgerWitness, 'lastCosignedAt' | 'lastCosignedSize'>,
): string {
  if (!w.lastCosignedAt) return 'Nothing cosigned'
  return `Size ${w.lastCosignedSize}, ${formatDateTime(w.lastCosignedAt)}`
}

// --- forms -------------------------------------------------------------------------------------

export interface WitnessForm {
  name: string
  submissionUrl: string
  monitorUrl: string
  vkey: string
  operator: string
  independent: boolean
  enabled: boolean
}

export const NAME_RULE = '1 to 63 characters.'

/** The address of a witness: https, or http only to a loopback address (the server applies the same rule). */
export function validUrl(v: string): boolean {
  let u: URL
  try {
    u = new URL(v)
  } catch {
    return false
  }
  if (u.username !== '' || u.password !== '' || u.search !== '' || u.hash !== '') return false
  if (u.protocol === 'https:') return true
  return u.protocol === 'http:' && ['localhost', '127.0.0.1', '[::1]'].includes(u.hostname)
}

/** A verifier key: `<name>+<8 hex digits>+<base64>`; the server checks the key itself. */
export function validVKey(v: string): boolean {
  const p = v.split('+')
  return (
    p.length >= 3 &&
    p[0] !== '' &&
    /^[0-9a-f]{8}$/.test(p[1] ?? '') &&
    /^[A-Za-z0-9+/=]+$/.test(p.slice(2).join('+'))
  )
}

export function validateWitnessForm(f: WitnessForm, editing: boolean): Record<string, string> {
  const e: Record<string, string> = {}
  const name = f.name.trim()
  if (name.length < 1 || name.length > 63) e.name = `The name is ${NAME_RULE}`
  if (!validUrl(f.submissionUrl.trim()))
    e.submissionUrl =
      'Use an https address (http is accepted only for localhost), without a user name, a query or a fragment.'
  if (f.monitorUrl.trim() !== '' && !validUrl(f.monitorUrl.trim()))
    e.monitorUrl = 'Use an https address, or leave it empty to use the submission address.'
  if (!editing && !validVKey(f.vkey.trim()))
    e.vkey =
      'A verifier key looks like name+0123abcd+AQ... (name, 8 hex digits, base64 with the type byte).'
  if (f.operator.length > 200) e.operator = 'At most 200 characters.'
  return e
}

export interface SettingsForm {
  threshold: string
  maxAge: string
  maxSkew: string
  colluding: string
}

export function settingsToForm(s: LedgerWitnessSettings): SettingsForm {
  return {
    threshold: String(s.threshold),
    maxAge: String(s.maxCosignatureAgeSeconds),
    maxSkew: String(s.maxCosignatureSkewSeconds),
    colluding: String(s.assumedColluding),
  }
}

const whole = (v: string): number => (/^\d{1,9}$/.test(v.trim()) ? Number(v.trim()) : Number.NaN)

export function validateSettingsForm(
  f: SettingsForm,
  enabledWitnesses: number,
): Record<string, string> {
  const e: Record<string, string> = {}
  const k = whole(f.threshold)
  if (Number.isNaN(k)) e.threshold = 'A whole number, 0 for no policy.'
  else if (k > 0 && k > enabledWitnesses)
    e.threshold = `The threshold cannot be above the ${enabledWitnesses} enabled witnesses.`
  else if (k > 0 && 2 * k <= enabledWitnesses)
    e.threshold = `With ${enabledWitnesses} witnesses the threshold must be more than half: two separate groups of ${k} witnesses could cosign two histories and nobody would see both.`
  const age = whole(f.maxAge)
  if (Number.isNaN(age) || age < 60 || age > 366 * 86400)
    e.maxAge = 'From 60 seconds to 366 days, in seconds.'
  const skew = whole(f.maxSkew)
  if (Number.isNaN(skew) || skew < 1 || skew > 86400) e.maxSkew = 'From 1 to 86400 seconds.'
  const f2 = whole(f.colluding)
  if (Number.isNaN(f2))
    e.colluding = 'A whole number, 0 to apply only the rule that k is more than half.'
  else if (!Number.isNaN(k) && k > 0 && f2 > 0 && splitViewNeeds(k, enabledWitnesses) <= f2)
    e.colluding = `With k = ${k} of ${enabledWitnesses}, a split view needs only ${splitViewNeeds(k, enabledWitnesses)} colluding witnesses; the policy needs more than ${f2}.`
  return e
}

/** The field of a form that a server error about a request member belongs to. */
export function fieldOfWitnessError(field: string): string {
  const f = field.replace(/^\/?(body\.)?/, '')
  return (
    {
      name: 'name',
      submissionUrl: 'submissionUrl',
      monitorUrl: 'monitorUrl',
      vkey: 'vkey',
      operator: 'operator',
      threshold: 'threshold',
      maxCosignatureAgeSeconds: 'maxAge',
      maxCosignatureSkewSeconds: 'maxSkew',
      assumedColluding: 'colluding',
    }[f] ?? f
  )
}
