// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Two additions of phase 22 that follow phases 19 and 20 (contract 0.49.0): the WAL allowance of the archive backlog in the switch-on dialog (409 wal_device_too_small), and the
// unfinished upgrade of the cluster that a cluster restore names and ends (design 24).
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import {
  backupMockState,
  setBackupSharedWal,
  setBackupUpgrade,
  setBackupWalTooSmall,
} from '@/mocks/backup'
import { applySwitches } from '@/mocks/switches'
import { renderApp } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const dialogOf = async (name: RegExp) => within(await screen.findByRole('dialog', { name }))

beforeEach(() => {
  sw('')
})

describe('the allowance of the archive backlog', () => {
  it('the dialog says what the device needs, and a device without the room refuses the switch-on with the sizes', async () => {
    const user = userEvent.setup()
    await renderApp('/backup')
    const server = (await endpoints.listServers()).items[0]!.id
    setBackupSharedWal([server])
    setBackupWalTooSmall([server])
    await endpoints.createBackupRepository({
      name: 'main',
      kind: 'directory',
      directory: '/var/lib/kingres/repositories/main',
    })
    await user.click(await screen.findByTestId('enable-backup'))
    const dlg = await dialogOf(/switch backup on/i)
    expect(await dlg.findByTestId('enable-wal-allowance')).toHaveTextContent(
      /64 segments \(1 GiB\)/,
    )
    await user.click(dlg.getByLabelText(/only around the backups/i))
    await user.click(dlg.getByLabelText(/every instance is reloaded now/i))
    await user.selectOptions(dlg.getByLabelText(`WAL device choice for ${server}`), 'acknowledge')
    await user.click(dlg.getByRole('button', { name: /^switch backup on$/i }))
    expect(await dlg.findByText(/the shared wal device is too small/i)).toBeInTheDocument()
    expect(backupMockState().on).toBe(false)
  })
})

describe('the restore of a cluster while an upgrade is unfinished', () => {
  it('the plan names the upgrade and the restore starts only when its id is typed', async () => {
    sw('backup=on')
    setBackupUpgrade({ name: '41', target: '0.3.1', state: 'mixed' })
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    await user.selectOptions(await screen.findByTestId('restore-kind'), 'cluster')
    await user.click(screen.getByTestId('restore-plan'))
    const view = within(await screen.findByTestId('restore-plan-view'))
    await user.click(view.getByTestId('restore-start'))
    const dlg = await dialogOf(/restore the cluster/i)
    expect(dlg.getByTestId('restore-upgrade-notice')).toHaveTextContent(/ends it/i)
    const go = dlg.getByRole('button', { name: /start the restore/i })
    await user.type(dlg.getByLabelText(/^type/i), 'restore')
    await user.type(dlg.getByTestId('restore-type-cluster'), 'prod-eu')
    await user.type(dlg.getByTestId('restore-type-point'), backupMockState().points[0]!.name)
    for (const box of within(dlg.getByTestId('restore-cluster-acks')).getAllByRole('checkbox'))
      await user.click(box)
    expect(go).toBeDisabled() // the id of the upgrade is not typed
    await user.type(dlg.getByTestId('restore-type-upgrade'), '41')
    await waitFor(() => expect(go).toBeEnabled())
    await user.click(go)
    expect(await dlg.findByText(/finished/i, undefined, { timeout: 30_000 })).toBeInTheDocument()
    expect(backupMockState().restores[0]!.state).toBe('completed')
  })
})
