// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The backup guide marks "First backup" done only when a run has ended complete: the backup of the first group
// is complete while the run still goes on, and stays so when a later group fails.
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import { delay, http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { backupMockState, resetBackupMock, setBackupOn } from '@/mocks/backup'
import { renderComponent } from './helpers'
import BackupSetupGuide from '@/components/backup/BackupSetupGuide.vue'

afterEach(() => mockServer.resetHandlers())

beforeEach(() => {
  resetBackupMock()
  setBackupOn(true)
})

describe('the step First backup of the backup guide', () => {
  it.each(['running', 'failed', 'partial'] as const)(
    'is not done while the only run is %s',
    async (state) => {
      const m = backupMockState()
      m.runs = m.runs.map((r) => ({ ...r, state }))
      await renderComponent(BackupSetupGuide, { enabled: true })
      await waitFor(() =>
        expect(screen.getByTestId('step-backup')).toHaveAttribute('aria-current', 'step'),
      )
    },
  )

  it('is done once a run has ended complete: the guide has nothing left to ask', async () => {
    await renderComponent(BackupSetupGuide, { enabled: true })
    await waitFor(() => expect(screen.queryByTestId('backup-guide')).toBeNull())
  })
})

describe('the backup guide while a list is still loading', () => {
  it('shows no step until the list of runs has answered, then the step that the runs say', async () => {
    const m = backupMockState()
    m.backups = m.backups.map((b) => ({ ...b, state: 'complete' as const }))
    m.runs = m.runs.map((r) => ({ ...r, state: 'failed' as const }))
    mockServer.use(
      http.get('*/api/v1/backup/runs', async ({ request }) => {
        await delay(300)
        return HttpResponse.json({ items: m.runs, nextCursor: null, url: request.url })
      }),
    )
    await renderComponent(BackupSetupGuide, { enabled: true })
    // the lists of repositories, schedules and backups have answered long before the runs: an unanswered list is not an empty one
    await new Promise((r) => setTimeout(r, 150))
    expect(screen.queryByTestId('backup-guide')).toBeNull()
    await waitFor(() =>
      expect(screen.getByTestId('step-backup')).toHaveAttribute('aria-current', 'step'),
    )
  })
})
