// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The backup settings that one server has of its own (contract 0.49.0, phase 22, placeholder revision): the two operations against the mock and the panel on the Settings tab.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { describeProblem, type ApiError } from '@/api/problem'
import { getState } from '@/mocks/http'
import { backupMockState } from '@/mocks/backup'
import { applySwitches } from '@/mocks/switches'
import { AUDIT_ACTION_LABEL } from '@/lib/status'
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

describe('the mock of the settings of one server', () => {
  it('sets, removes and shows the overrides of a server of the cluster', async () => {
    await signInAs(createPinia())
    const id = getState().servers[0]!.id
    const first = await endpoints.getServerBackupSettings(id)
    ok(first, 'BackupServerSettings')
    expect(first.overrides).toEqual({})
    const set = await endpoints.setServerBackupSettings(id, {
      pushParallelism: 6,
      rateLimitMegabytesPerSecond: 0,
    })
    ok(set, 'BackupServerSettings')
    expect(set.overrides).toEqual({ pushParallelism: 6, rateLimitMegabytesPerSecond: 0 })
    expect(set.effective.pushParallelism).toBe(6)
    expect((await endpoints.getBackupSettings()).servers?.[id]?.pushParallelism).toBe(6)
    // null removes one, a name that is left out stays
    const cut = await endpoints.setServerBackupSettings(id, { pushParallelism: null })
    expect(cut.overrides).toEqual({ rateLimitMegabytesPerSecond: 0 })
    await endpoints.setServerBackupSettings(id, { rateLimitMegabytesPerSecond: null })
    expect(backupMockState().serverSettings[id]).toBeUndefined()
  })

  it('refuses a value out of its range, a setting that cannot be overridden and a server that is not there', async () => {
    await signInAs(createPinia())
    const id = getState().servers[0]!.id
    const e = await refused(endpoints.setServerBackupSettings(id, { pushParallelism: 9 }))
    expect(e?.code).toBe('validation_failed')
    expect(describeProblem(e).fieldErrors['/pushParallelism']).toBeTruthy()
    const e2 = await refused(
      endpoints.setServerBackupSettings(id, { helperDeadlineSeconds: 30 } as never),
    )
    expect(e2?.code).toBe('validation_failed')
    expect(backupMockState().serverSettings[id]).toBeUndefined()
    expect((await refused(endpoints.getServerBackupSettings('nowhere')))?.code).toBe('not_found')
    expect(AUDIT_ACTION_LABEL.setServerBackupSettings).toBeTruthy()
  })
})

describe('the panel of the settings of one server', () => {
  it('shows what the server runs with, saves a number, and removes it when the field is emptied', async () => {
    const user = userEvent.setup()
    await renderApp('/backup?tab=settings')
    const panel = within(await screen.findByTestId('server-settings'))
    const rate = await panel.findByLabelText(/read rate of a backup/i)
    await waitFor(() => expect(rate).toHaveValue(''))
    await user.type(rate, '99999')
    await user.click(panel.getByRole('button', { name: /save for this server/i }))
    expect(await panel.findByText(/whole number from 0 to 10000/i)).toBeInTheDocument()
    await user.clear(rate)
    await user.type(rate, '20')
    await user.click(panel.getByRole('button', { name: /save for this server/i }))
    const id = getState().servers[0]!.id
    await waitFor(() =>
      expect(backupMockState().serverSettings[id]?.rateLimitMegabytesPerSecond).toBe(20),
    )
    // the panel reads the override back before it is emptied
    await waitFor(() => expect(panel.getByTestId('server-settings-server')).toBeInTheDocument())
    await waitFor(() => expect(rate).toHaveValue('20'))
    await user.clear(rate)
    await user.click(panel.getByRole('button', { name: /save for this server/i }))
    await waitFor(() => expect(backupMockState().serverSettings[id]).toBeUndefined())
  })

  it('does not offer the overrides as a group of the cluster settings', async () => {
    await renderApp('/backup?tab=settings')
    const group = (await screen.findByTestId('settings-group')) as HTMLSelectElement
    expect([...group.options].map((o) => o.value)).not.toContain('servers')
  })
})
