// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// What can be done to a restore that was started, by what the contract says (resumeRestore, rollbackRestore,
// takeOverRestore, cleanupRestore). A restore of an instance or of a cluster that passed its point of no return pauses when a step
// fails: its TASK is paused (the restore itself stays `running`; its states are planned, running, completed, failed, canceled and
// rolledBack). Resume, rollback and take over are for that paused restore only (the server answers 404 or 409 otherwise); take over
// is for the one whose server is lost for good, a person's judgment that the console cannot make, so it is offered with a warning
// and only while the restore is paused. Cleaning up is for a restore that finished. A restore of a table or of a database keeps nothing and has no journal.
import type { components } from '@/api/schema'

type Restore = components['schemas']['Restore']
export type RestoreEnd = 'resume' | 'rollback' | 'takeover' | 'cleanup'

export interface RestoreEndOffer {
  /** the action applies to this restore now */
  offered: boolean
  /** when it does not: why, in one sentence */
  reason: string
}

/** How the task of the restore is known: its state, 'unknown' when it was not read, 'none' when the restore has no task. */
export type RestoreTaskState =
  'pending' | 'running' | 'paused' | 'failed' | 'done' | 'unknown' | 'none'

const yes: RestoreEndOffer = { offered: true, reason: '' }
const no = (reason: string): RestoreEndOffer => ({ offered: false, reason })

/** True for the kinds that stop instances and keep old data directories: only these have a journal to resume, roll back, take over or clean up. */
export function hasJournal(r: Pick<Restore, 'kind'>): boolean {
  return r.kind === 'instance' || r.kind === 'cluster'
}

export function restoreEndOffers(
  r: Pick<Restore, 'kind' | 'state'>,
  task: RestoreTaskState,
): Record<RestoreEnd, RestoreEndOffer> {
  if (!hasJournal(r)) {
    const none = no(
      'A restore of a table or of a database keeps nothing to resume, roll back or clean up.',
    )
    return { resume: none, rollback: none, takeover: none, cleanup: none }
  }
  const running = r.state === 'running'
  const paused = running && task === 'paused'
  const notPaused = !running
    ? `The restore is ${r.state === 'rolledBack' ? 'rolled back' : r.state}, not paused.`
    : task === 'unknown' || task === 'none'
      ? 'The task of this restore cannot be read, so it is not known whether it is paused.'
      : 'The restore is still running; it can be taken over only after a step failed and it paused.'
  return {
    resume: paused ? yes : no(notPaused),
    rollback: paused ? yes : no(notPaused),
    takeover: paused ? yes : no(notPaused),
    cleanup:
      r.state === 'completed'
        ? yes
        : no(
            r.state === 'rolledBack'
              ? 'A rolled back restore has no old data directory left to remove.'
              : 'Only a finished restore has old data directories to remove.',
          ),
  }
}
