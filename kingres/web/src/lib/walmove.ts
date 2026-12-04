// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A move of the WAL that paused with `startedWithWarning` is past its point of no return: the instance runs on the new directory and only the cleanup is
// left. The sentence below is shown before every Resume of such a pause (the task dialog and the task list), and `kingres-cli task resume` says the same.
import type { Task } from '@/api/types'

export const WAL_MOVE_WARNING_RESUME =
  'Resuming accepts the warning and removes the old WAL directory of the instance. Cancelling does not keep it either: ' +
  'nothing is rolled back, the instance stays on the new directory, and the server removes the old directory after ' +
  'walMove.orphanMinutes (10 by default) or when kingresd starts again. Check the cause first.'

/** True for a paused wal.move whose pause is the warning after the start (the task detail begins with the reason). */
export function isWalMoveWarningPause(
  task: Pick<Task, 'kind' | 'state' | 'detail'> | null | undefined,
): boolean {
  return (
    !!task &&
    task.kind === 'wal.move' &&
    task.state === 'paused' &&
    (task.detail ?? '').startsWith('startedWithWarning')
  )
}
