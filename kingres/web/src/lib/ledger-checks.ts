// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The words of the check `anchors` and of the scheduled audit of the publication (contract 0.37.0, phase 18 task 1): how a result looks,
// what a finding means, and the whole of what a result does not prove. The texts of a report (details, sentences of what was checked) are
// the server's and are drawn through SafeName; nothing here parses them.
import type { StatusMeta } from './status'
import type { LedgerAuditDatabase } from '@/api/types'

/** A result of a check or of one of its items. `incomplete` is deliberately not a pass: an input that the check needs was missing. */
export const CHECK_RESULT: Record<string, StatusMeta> = {
  ok: { tone: 'ok', icon: '✓', label: 'OK' },
  failed: { tone: 'danger', icon: '✖', label: 'Failed' },
  incomplete: {
    tone: 'warn',
    icon: '▲',
    label: 'Incomplete',
    hint: 'An input that the check needs was missing, so it could not say. This is not a pass.',
  },
}

export function checkResultMeta(result: string): StatusMeta {
  return (
    CHECK_RESULT[result] ?? { tone: 'neutral', icon: '○', label: result.slice(0, 20) || 'Unknown' }
  )
}

export const CHECK_KIND_LABEL: Record<string, string> = {
  anchors: 'Anchors',
  publication: 'Publication audit',
}

export const CHECK_SOURCE_LABEL: Record<string, string> = {
  task: 'Verification task',
  scheduled: 'Scheduled audit',
  requested: 'Audit requested now',
  acknowledged: 'Acknowledgement of a finding',
}

/** What the finding of a log means, in one sentence. */
export const FINDING_TEXT: Record<string, string> = {
  altered:
    'Altered: what is published is not what its checkpoint, its signature or the database says.',
  behind: 'Behind: the database has moved on and the newest checkpoint is old.',
  unreadable: 'Unreadable: the audit could not read what it audits, so it cannot say.',
}

export const AUDIT_NOT_PROVED =
  'The audit runs on the server that publishes. It shows that the publication is internally intact and matches the database as this cluster reports it; it does not show that no other history was published elsewhere (a mirror or kingres-verify monitor does), and a superuser who controls the whole cluster can change the publication and the audit together (anchors tell).'

export const ANCHORS_NOT_PROVED =
  'The check runs on the server whose evidence it checks. Run kingres-verify anchors with a trust file of your own for the independent check.'

/** The one-line state of the audit of a database. */
export function auditStateText(d: LedgerAuditDatabase): string {
  if (d.state === 'disabled') return 'Off'
  if (d.state === 'running') return `Running (${d.logsChecked} of ${d.logsTotal} logs)`
  return d.lastFinishedAt ? 'Idle' : 'Not run yet'
}

/** The findings of the logs of a database now, or null when there are none. */
export function auditFindings(d: LedgerAuditDatabase): string | null {
  const parts: string[] = []
  if (d.altered) parts.push(`${d.altered} altered`)
  if (d.behind) parts.push(`${d.behind} behind`)
  if (d.unreadable) parts.push(`${d.unreadable} unreadable`)
  return parts.length ? parts.join(', ') : null
}

export const INTERVAL_RANGE = { min: 300, max: 604800 } as const

/** What an acknowledgement of an altered finding means (the dialog says it before anything is typed). */
export const AUDIT_ACK_TEXT: readonly string[] = [
  'The audit found that what is published for this database is not what its checkpoint, its signature or the database itself says. That finding is kept, and so is the critical alert, whatever a later audit finds: a clean audit does not clear it, because putting the old bytes back does not undo that they were changed.',
  'Acknowledging accepts the publication as it is now. The earlier reports stay, the finding is cleared, and the next audit (started at once) takes the publication as it is now for its baseline: a later shrink, wipe or rollback is measured from there.',
  'It repairs nothing and hides nothing; the reason you give is part of the audit entry. Acknowledge only when the cause is known (a restore, a repair), never to silence an alert whose cause is not.',
]

/** How to settle a finding about a restore or an import: the order matters, because the audit raises a difference with the database again while the log is active. */
export const AUDIT_ACK_RESTORE_TEXT =
  'After a restore from an older backup, or when the database was replaced by a dump or an import (a new chain), the log is stopped by the publisher and the shard group is acknowledged under "Overview" (a new epoch). Acknowledge the finding of the audit after that, once: while the old log is still active the audit finds the same difference again and the finding returns.'
