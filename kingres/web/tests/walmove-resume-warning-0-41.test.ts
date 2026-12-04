// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Resuming a move of the WAL that paused with startedWithWarning removes the old directory (the instance runs on the new one and only the cleanup is
// left). The task dialog says so before Resume, only for that pause; the task list says it beside the pause.
import { afterEach, describe, expect, it } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import { WAL_MOVE_WARNING_RESUME, isWalMoveWarningPause } from '@/lib/walmove'
import { createTask } from '@/mocks/state'
import { getState } from '@/mocks/http'
import { disposeBuiltApps, renderComponent } from './helpers'

afterEach(() => disposeBuiltApps())

function pausedMove(kind: 'wal.move' | 'preload.update', detail: string) {
  return createTask(getState(), {
    kind,
    subject: { type: 'walmove', id: 's1' } as never,
    steps: ['Check the plan', 'Move the WAL of instance 1'],
    cancellable: true,
    detail,
    apply: () => undefined,
    durationMs: 600_000,
    pauseAt: 0,
  })
}

async function open(task: ReturnType<typeof pausedMove>) {
  await renderComponent(TaskActionDialog, {
    title: 'Move the WAL',
    confirmLabel: 'Start',
    start: () => Promise.resolve(task),
  })
  await fireEvent.click(screen.getByRole('button', { name: 'Start' }))
  await waitFor(() => expect(screen.getByTestId('resume-task')).toBeTruthy())
}

describe('the sentence before Resume of a move paused with a warning', () => {
  it('knows the pause by its reason', () => {
    const t = {
      kind: 'wal.move',
      state: 'paused',
      detail: 'startedWithWarning: a standby does not stream',
    } as never
    expect(isWalMoveWarningPause(t)).toBe(true)
    expect(
      isWalMoveWarningPause({
        kind: 'wal.move',
        state: 'paused',
        detail: 'stopWaitExceeded',
      } as never),
    ).toBe(false)
    expect(
      isWalMoveWarningPause({
        kind: 'preload.update',
        state: 'paused',
        detail: 'startedWithWarning',
      } as never),
    ).toBe(false)
    expect(
      isWalMoveWarningPause({
        kind: 'wal.move',
        state: 'running',
        detail: 'startedWithWarning',
      } as never),
    ).toBe(false)
    expect(WAL_MOVE_WARNING_RESUME).toContain('removes the old WAL directory')
    expect(WAL_MOVE_WARNING_RESUME).toContain('Cancelling does not keep it')
  })
  it('is shown in the dialog for startedWithWarning and not for another pause', async () => {
    await open(pausedMove('wal.move', 'startedWithWarning: a standby does not stream'))
    expect(screen.getByTestId('walmove-resume-warning').textContent).toContain(
      'removes the old WAL directory',
    )
  })
  it('is not shown for stopWaitExceeded', async () => {
    await open(pausedMove('wal.move', 'stopWaitExceeded'))
    expect(screen.queryByTestId('walmove-resume-warning')).toBeNull()
  })
})
