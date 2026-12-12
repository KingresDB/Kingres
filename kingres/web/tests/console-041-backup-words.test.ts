// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C18: the raw code of a repository check is a sentence that points to the checkbox, a partial run is shown as
// partial, and the restart dialog of the Backup overview keeps its progress when the card that opened it goes away.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { plainRepositoryText } from '@/lib/backup-text'
import { ApiError, describeProblem } from '@/api/problem'
import { backupMockState, setBackupRestartPending } from '@/mocks/backup'
import { applySwitches } from '@/mocks/switches'
import { getState } from '@/mocks/http'
import { renderApp } from './helpers'

describe('the words of a repository check', () => {
  it('replaces the code by a sentence that points to the checkbox and keeps the rest', () => {
    const text = plainRepositoryText(
      'repository_plain_directory_not_acknowledged: /srv/backup is not a mount point; confirm that it is a plain directory',
    )
    expect(text).not.toMatch(/repository_plain/)
    expect(text).toMatch(/Tick the box/)
    expect(text).toMatch(/\/srv\/backup is not a mount point/)
  })

  it('leaves other text alone and makes words of an unknown code', () => {
    expect(plainRepositoryText('The name is taken.')).toBe('The name is taken.')
    expect(plainRepositoryText('repository_something_new')).toBe('Repository: something new.')
  })

  it('is used for a field error and for a code the panel has no entry for', () => {
    const field = describeProblem(
      new ApiError({
        type: 'about:blank',
        title: 'Validation failed',
        status: 400,
        code: 'validation_failed',
        errors: [
          {
            field: 'directory',
            message: 'repository_plain_directory_not_acknowledged: /srv is not a mount point',
          },
        ],
      }),
    )
    expect(field.fieldErrors.directory).toMatch(/Tick the box/)
    const unknown = describeProblem(
      new ApiError({
        type: 'about:blank',
        title: 'Conflict',
        status: 409,
        code: 'repository_plain_directory_not_acknowledged' as never,
        detail: 'repository_plain_directory_not_acknowledged: /srv is not a mount point',
      }),
    )
    expect(unknown.message).toMatch(/Tick the box/)
    expect(unknown.message).not.toMatch(/repository_plain/)
  })
})

describe('the Backup overview', () => {
  beforeEach(() => {
    applySwitches(new URLSearchParams('backup=on'), getState())
  })

  it('shows a partial run as partial', async () => {
    backupMockState().runs[0]!.state = 'partial'
    await renderApp('/backup')
    const badge = await screen.findByTestId('run-state-1')
    expect(badge).toHaveTextContent(/partial/i)
    expect(badge).toHaveTextContent(/some groups were not backed up/i)
    expect(badge).toHaveClass('tone-warning')
  })

  it('keeps the restart dialog and its progress when the card that opened it goes away', async () => {
    const user = userEvent.setup()
    setBackupRestartPending(true)
    await renderApp('/backup')
    const overview = within(await screen.findByTestId('backup-overview'))
    await user.click(await overview.findByTestId('restart-archiving'))
    const dlg = within(await screen.findByRole('dialog', { name: /restart pending instances/i }))
    // The card goes away (the first instance has restarted and the overview no longer reports a restart).
    setBackupRestartPending(false)
    await user.click(dlg.getByRole('checkbox'))
    await user.click(dlg.getByRole('button', { name: /restart now/i }))
    await waitFor(() => expect(screen.getByRole('dialog')).toBeInTheDocument())
    await new Promise((r) => setTimeout(r, 400))
    expect(screen.getByRole('dialog', { name: /restart pending instances/i })).toBeInTheDocument()
  })
})
