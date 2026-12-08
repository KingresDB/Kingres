// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The retention policy of one repository (contract 0.49.0, phase 22, placeholder revision): the two operations against the mock, the dialog that edits it, and the words of the
// two problems and five alerts that came with it.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { ApiError, describeProblem } from '@/api/problem'
import { getState } from '@/mocks/http'
import { backupMockState, setBackupOn } from '@/mocks/backup'
import { applySwitches } from '@/mocks/switches'
import { alertKindLabel } from '@/lib/status'
import { ok } from './schema-check'
import { renderApp, signInAs } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const refused = (p: Promise<unknown>) =>
  p.then(
    () => null,
    (e: unknown) => e as ApiError,
  )

beforeEach(() => {
  sw('backup=on')
})

const POLICY = {
  fullCount: 4,
  fullDays: 30,
  incrementalPerFull: 3,
  archiveDays: 7,
  keepRestorePoints: 10,
}

describe('the mock of the retention policy', () => {
  it("answers the default, takes the five numbers and says that the policy is the repository's own", async () => {
    await signInAs(createPinia())
    const first = await endpoints.getBackupRetention(1)
    ok(first, 'BackupRetention')
    expect(first).toMatchObject({
      fullCount: 2,
      fullDays: 14,
      incrementalPerFull: 6,
      archiveDays: 0,
      default: true,
    })
    const set = await endpoints.setBackupRetention(1, POLICY)
    ok(set, 'BackupRetention')
    expect(set).toMatchObject({ ...POLICY, default: false, keepVerifiedDays: 30 })
    expect((await endpoints.getBackupRetention(1)).fullCount).toBe(4)
    expect(backupMockState().retention[1]).toEqual(POLICY)
  })

  it('refuses a number out of its range with a pointer, and a repository that is not there', async () => {
    await signInAs(createPinia())
    const e = await refused(
      endpoints.setBackupRetention(1, { ...POLICY, fullCount: 0, keepRestorePoints: -1 }),
    )
    expect(e?.code).toBe('validation_failed')
    expect(describeProblem(e).fieldErrors['/fullCount']).toBeTruthy()
    expect(describeProblem(e).fieldErrors['/keepRestorePoints']).toBeTruthy()
    expect(backupMockState().retention[1]).toBeUndefined()
    expect((await refused(endpoints.getBackupRetention(99)))?.code).toBe('not_found')
    expect((await refused(endpoints.setBackupRetention(99, POLICY)))?.code).toBe('not_found')
  })

  it('answers backup_disabled while the feature is off', async () => {
    setBackupOn(false)
    await signInAs(createPinia())
    expect((await refused(endpoints.getBackupRetention(1)))?.code).toBe('backup_disabled')
  })
})

describe('the retention dialog', () => {
  it('shows the policy, saves the five numbers and refuses a number out of range on the page', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=repositories')
    await user.click(await screen.findByRole('button', { name: /retention policy/i }))
    const dlg = within(await screen.findByRole('dialog', { name: /retention policy/i }))
    const count = await dlg.findByLabelText(/full backups kept/i)
    await waitFor(() => expect(count).toHaveValue('2'))
    expect(dlg.getByTestId('retention-settings')).toHaveTextContent(
      /30 days after its verification/,
    )
    await user.clear(count)
    await user.type(count, '0')
    await user.click(dlg.getByRole('button', { name: /^save$/i }))
    expect(await dlg.findByText(/whole number from 1 to 1000/i)).toBeInTheDocument()
    expect(backupMockState().retention[1]).toBeUndefined()
    await user.clear(count)
    await user.type(count, '5')
    await user.click(dlg.getByRole('button', { name: /^save$/i }))
    await waitFor(() => expect(backupMockState().retention[1]?.fullCount).toBe(5))
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: /retention policy/i })).toBeNull(),
    )
  })
})

describe('the words of the new alerts and problems', () => {
  it('names the five alerts in words and the two problems with a heading', async () => {
    for (const kind of [
      'backupOverdue',
      'repositoryFull',
      'restoreNeedsAttention',
      'restoreRunning',
      'noVerifiedBackup',
    ]) {
      expect(alertKindLabel(kind), kind).not.toBe(kind)
    }
    const full = describeProblem(
      new ApiError({ type: 'about:blank', title: 'x', status: 409, code: 'repository_full' }),
    )
    expect(full.heading).toMatch(/repository is full/i)
    const major = describeProblem(
      new ApiError({ type: 'about:blank', title: 'x', status: 409, code: 'engine_major_mismatch' }),
    )
    expect(major.heading).toMatch(/another PostgreSQL major/i)
  })
})
