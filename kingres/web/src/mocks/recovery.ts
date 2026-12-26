// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The recovery reports of issue 118 (ADR 0089) for the mock API: the recovery of each group of a failover (service, redundancy and what clients
// observed, apart), the redundancy episodes, and the observations an operator records. Like the real server, nothing is invented: a time that
// the failover record does not have is null, and a group without an episode has an unknown redundancy.
import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { created, ok, problem, validationFailed, type Ctx, type Handler } from './http'

type S = components['schemas']

const observations: S['RecoveryObservation'][] = []
let nextId = 1

const NOT_CLAIMED = [
  'The length of the outage as a client saw it: the first failed request is known only to the client.',
  'A recovery point objective: whether an acknowledged operation was lost is known only by comparing a client’s own log with the data.',
  'Redundancy before the first check that saw the shortage, and any shortage shorter than the check interval.',
]

const at = (iso: string, seconds: number): string =>
  new Date(Date.parse(iso) + seconds * 1000).toISOString()

function recoveryOf(c: Ctx): S['FailoverRecoveryReport'] {
  const id = Number(c.params.reportId)
  const r = c.s.failover.reports.find((x) => x.id === id)
  if (!r) throw problem('not_found')
  const mine = observations.filter(
    (o) => o.subjectType === 'failoverReport' && o.subjectId === String(id),
  )
  const groups: S['RecoveryGroup'][] = r.groups.map((g) => {
    const seen = mine.filter((o) => o.shardGroupId === null || o.shardGroupId === g.shardGroupId)
    const first = (kind: string) =>
      seen
        .filter((o) => o.kind === kind && o.result === 'pass' && o.observedAt >= r.startedAt)
        .sort((a, b) => a.observedAt.localeCompare(b.observedAt))[0]
    const promoted = g.outcome === 'done' ? at(r.startedAt, 3) : null
    const finished = r.finishedAt ?? null
    const read = first('clientRead')
    const write = first('clientWrite')
    const ms = (
      kind: S['RecoveryMilestone']['kind'],
      when: string | null | undefined,
      source: S['RecoveryMilestone']['source'],
    ): S['RecoveryMilestone'] => ({
      kind,
      at: when ?? null,
      source: when ? source : 'unknown',
      detail: '',
    })
    const base = r.startedAt
    const dur = (when: string | null | undefined): number | null =>
      when ? (Date.parse(when) - Date.parse(base)) / 1000 : null
    return {
      shardGroupId: g.shardGroupId,
      fromServerId: g.fromServerId,
      toServerId: g.toServerId ?? null,
      outcome: g.outcome as S['RecoveryGroup']['outcome'],
      reference: {
        kind: 'decided',
        at: base,
        source: 'recorded',
        detail: 'the failover task started',
      },
      milestones: [
        ms('detected', null, 'recorded'),
        ms('decided', base, 'recorded'),
        ms('promoted', promoted, 'recorded'),
        ms('writesResumed', null, 'recorded'),
        ms('taskFinished', finished, 'recorded'),
        ms('firstClientRead', read?.observedAt, 'external'),
        ms('firstClientWrite', write?.observedAt, 'external'),
        ms('redundancyRestored', null, 'recorded'),
      ],
      durations: {
        toPromoted: dur(promoted),
        toTaskFinished: dur(finished),
        toFirstClientRead: dur(read?.observedAt),
        toFirstClientWrite: dur(write?.observedAt),
        toWritesResumed: null,
        toRedundancyRestored: null,
      },
      redundancy: {
        requested: 1,
        minStreaming: null,
        lastStreaming: null,
        degradedSince: null,
        restoredAt: null,
        degradedSeconds: null,
        episodeId: null,
        open: false,
        known: false,
        preExisting: false,
        restoredAtIsUpperBound: false,
        alertKind: 'groupUnderReplicated',
        alertSubject: `cluster|group:${g.shardGroupId}`,
        outstandingAction: '',
      },
      observations: seen,
    }
  })
  return {
    reportId: id,
    trigger: r.trigger as S['FailoverRecoveryReport']['trigger'],
    outcome: r.outcome,
    startedAt: r.startedAt,
    finishedAt: r.finishedAt ?? null,
    resolutionSeconds: 10,
    groups,
    notClaimed: NOT_CLAIMED,
  }
}

/** The drill report of a restore of the backup mock: `restore` is its record, `state` as the restore has it. */
export function drillOf(restore: S['Restore']): S['RestoreDrill'] {
  const mine = observations.filter(
    (o) => o.subjectType === 'restore' && o.subjectId === String(restore.id),
  )
  const checks = mine
    .filter((o) => o.kind === 'dataCheck' || o.kind === 'applicationCheck')
    .map((o) => ({
      name: o.name,
      kind: o.kind as 'dataCheck' | 'applicationCheck',
      result: (o.result ?? 'fail') as 'pass' | 'fail',
      observedAt: o.observedAt,
      observer: o.recordedBy,
      detail: o.detail,
      outsideWindow: false,
    }))
  const last = mine.find((o) => o.kind === 'lastConfirmedTransaction') ?? null
  const unknown: string[] = []
  if (!last) unknown.push('the last transaction the clients had confirmed before the loss')
  if (checks.length === 0)
    unknown.push('the result of any data check or application check on the restored copy')
  // Only checks of a completed restore, made after it finished, count; a last confirmed transaction alone never passes the drill.
  const counted = checks.filter(
    (x) =>
      restore.state === 'completed' && restore.finishedAt && x.observedAt >= restore.finishedAt,
  )
  let status: S['RestoreDrill']['status'] = 'untested'
  if (restore.state === 'running') status = 'inProgress'
  else if (['failed', 'canceled', 'rolledBack'].includes(restore.state)) status = 'failed'
  else if (restore.state === 'completed')
    status = counted.some((x) => x.result === 'fail')
      ? 'failed'
      : counted.length === 0
        ? 'completedUnchecked'
        : 'passed'
  return {
    restoreId: restore.id,
    kind: restore.kind,
    state: restore.state,
    status,
    startedAt: restore.startedAt ?? null,
    finishedAt: restore.finishedAt ?? null,
    requestedRecoveryPoint: restore.target ?? null,
    restoredTo: (restore.report as { restorePoint?: unknown } | null)?.restorePoint ?? null,
    backup: null,
    lastConfirmedTransaction: last,
    checks,
    unknown,
    notClaimed: NOT_CLAIMED.slice(0, 2),
  }
}

function record(c: Ctx): ReturnType<Handler> {
  const b = (c.body ?? {}) as S['RecoveryObservationRequest']
  const errors: { field: string; message: string }[] = []
  if (b.subjectType !== 'failoverReport' && b.subjectType !== 'restore')
    errors.push({ field: 'subjectType', message: 'must be failoverReport or restore' })
  if (
    ![
      'clientRead',
      'clientWrite',
      'dataCheck',
      'applicationCheck',
      'lastConfirmedTransaction',
    ].includes(b.kind)
  )
    errors.push({ field: 'kind', message: 'is not a kind of observation' })
  if ((b.kind === 'dataCheck' || b.kind === 'applicationCheck') && !b.result)
    errors.push({ field: 'result', message: 'a data check and an application check need a result' })
  if (b.kind === 'lastConfirmedTransaction' && b.result)
    errors.push({ field: 'result', message: 'the last confirmed transaction has no result' })
  if (!b.observedAt || Date.parse(b.observedAt) > Date.now() + 5 * 60_000)
    errors.push({ field: 'observedAt', message: 'is required and cannot lie in the future' })
  if ((b.detail ?? '').length > 500) errors.push({ field: 'detail', message: 'is too long' })
  if (errors.length > 0) throw validationFailed(errors)
  if (!/^[1-9][0-9]*$/.test(b.subjectId))
    throw problem('unprocessable', 'The subject id is not canonical.')
  if ((b.kind === 'clientRead' || b.kind === 'clientWrite') && !b.result)
    throw problem('unprocessable', 'A client read or write needs a result.')
  if (b.kind === 'clientRead' || b.kind === 'clientWrite') {
    if (b.subjectType === 'failoverReport' && b.shardGroupId == null)
      throw problem('unprocessable', 'A client read or write of a failover names its group.')
  }
  const known =
    b.subjectType === 'failoverReport'
      ? c.s.failover.reports.some((x) => String(x.id) === b.subjectId)
      : true
  if (!known) throw problem('not_found')
  const o: S['RecoveryObservation'] = {
    id: nextId++,
    subjectType: b.subjectType,
    subjectId: b.subjectId,
    shardGroupId: b.shardGroupId ?? null,
    kind: b.kind,
    name: b.name ?? '',
    result: b.result ?? null,
    observedAt: b.observedAt,
    detail: b.detail ?? '',
    recordedBy: 'admin',
    recordedAt: new Date().toISOString(),
    source: 'external',
    outsideWindow: false,
  }
  observations.push(o)
  return created(o)
}

export function recoveryHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    getFailoverRecoveryReport: (c) => ok(recoveryOf(c)),
    listRedundancyEpisodes: () => ok({ items: [], nextCursor: null, resolutionSeconds: 10 }),
    recordRecoveryObservation: record,
  }
}
