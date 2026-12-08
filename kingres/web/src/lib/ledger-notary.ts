// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The Notary tab of the Ledger page (contract 0.51.0, design phase8-multinode-ledger.md 5.2, 18, 23 and 26): the words and the states
// of a log at the notary. Nothing here claims more than the design does: validators that the operator of the cluster or the project
// runs are one trust domain with the operator; the notary shows that the mechanism works under faulty and conflicting participants.

import type { LedgerNotary, LedgerNotaryLog } from '@/api/types'
import { safeText } from './safe-text'
import type { StatusMeta } from './status'

export const NOTARY_INTRO_TEXT =
  'The notary is a network of validators that agrees on one ordered record of the signed checkpoints of the aggregate logs. A checkpoint that rewrites, rolls back or forks a log the notary has seen is refused, and two checkpoints of one size signed with the key of a log are kept as evidence. An auditor whose trust file has a notary policy needs a registration proof of exactly the checkpoint it judges.'

export const NOTARY_TRUST_DOMAIN_TEXT =
  'Validators that are run by the project, or by the operator of this cluster, are one trust domain with the party they are meant to constrain: a network of four validators under one administrator survives crashes and bugs of up to a third of its voting power, and does not survive that administrator. They show that the mechanism works. Only validators of other organisations, with more than two thirds of the voting power honest, give an auditor protection against the operator.'

export const NOTARY_OFF_TEXT =
  'The submission to the notary is off. Nothing is sent and nothing is asked. A cluster that does not run a notary needs nothing here and uses only the witnesses.'

export const NOTARY_NOT_CONFIGURED_TEXT =
  'The submission is on, but this server has no notary node configured (ledger-notary-api in the configuration of kingresd), so nothing is submitted. The manager leader needs the address of a node; kingresd can also run that node as a child process (ledger-notary-binary and ledger-notary-home).'

const PHASES: Record<string, StatusMeta> = {
  current: {
    tone: 'ok',
    icon: '✔',
    label: 'Recorded',
    hint: 'The notary holds the newest checkpoint of this log.',
  },
  behind: {
    tone: 'warn',
    icon: '▲',
    label: 'Being submitted',
    hint: 'The notary holds an older checkpoint. The server submits the newest one with a consistency proof; if the notary refused it, the reason is shown.',
  },
  notRegistered: {
    tone: 'warn',
    icon: '▲',
    label: 'Not registered',
    hint: 'The notary has no log with this origin. The members of the notary must register it with a transaction signed by more than two thirds of them; nothing is submitted until then.',
  },
  ahead: {
    tone: 'danger',
    icon: '✖',
    label: 'Notary is ahead',
    hint: 'The notary holds a larger tree than this cluster has: the state of this cluster may have been restored from an old backup. Nothing is overwritten from here; the way out is a new epoch of the log.',
  },
  diverged: {
    tone: 'danger',
    icon: '✖',
    label: 'Histories differ',
    hint: 'The notary holds another root for the same size. One of the two histories is not the one the other saw.',
  },
  equivocating: {
    tone: 'danger',
    icon: '✖',
    label: 'Frozen by the notary',
    hint: 'The notary recorded two checkpoints of one size signed with the key of this log and froze it. Both signed notes are kept as evidence.',
  },
  closed: {
    tone: 'neutral',
    icon: '○',
    label: 'Closed',
    hint: 'The notary recorded the closing of this log (a new epoch).',
  },
}

/** The badge of a phase; a phase this console does not know is shown as sent. */
export function notaryPhaseMeta(phase: string): StatusMeta {
  return PHASES[phase] ?? { tone: 'neutral', icon: '○', label: safeText(phase, 40) }
}

/** `N of M logs recorded`. */
export function recordedLine(n: Pick<LedgerNotary, 'logs'>): string {
  const total = n.logs.length
  const current = n.logs.filter((l: LedgerNotaryLog) => l.phase === 'current').length
  return `${current} of ${total} ${total === 1 ? 'log' : 'logs'} recorded`
}

/** How long the node has not been fine, in words. */
export function downText(seconds: number): string {
  if (seconds < 60) return `${seconds} seconds`
  if (seconds < 3600) return `${Math.round(seconds / 60)} minutes`
  return `${Math.round(seconds / 3600)} hours`
}
