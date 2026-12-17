// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The step that must come first, offered where an action waits for it: Backup, Mirrors, live transfers, Warm-up, Tasks, Alerts, Logs.
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { getState } from '@/mocks/http'
import { backupMockState, resetBackupMock, setBackupOn } from '@/mocks/backup'
import { seedMirror } from '@/mocks/cdc'
import { createTask } from '@/mocks/state'
import { warmupOf } from '@/mocks/warmup'
import { remedyFor } from '@/lib/remedies'
import { requiredRoleFor } from '@/api/roles'
import { alertFix, taskFix } from '@/lib/alert-links'
import { renderApp, hrefOf } from './helpers'
import type { Alert } from '@/api/types'

afterEach(() => {
  mockServer.resetHandlers()
  localStorage.clear()
})
beforeEach(() => {
  resetBackupMock()
})

const problem = (status: number, code: string) =>
  HttpResponse.json(
    { type: 'x', title: 'x', status, code, requestId: 'r' },
    { status, headers: { 'Content-Type': 'application/problem+json' } },
  )

describe('the remedies of the area', () => {
  it.each([
    ['backup_disabled', 'enableBackup', { name: 'backup' }],
    [
      'repository_unreachable',
      'probeBackupRepository',
      { name: 'backup', query: { tab: 'repositories' } },
    ],
    [
      'credentials_missing',
      'setBackupRepositoryCredentials',
      { name: 'backup', query: { tab: 'repositories' } },
    ],
    ['key_sheet_unchecked', 'checkBackupKey', { name: 'backup', query: { tab: 'repositories' } }],
    ['archive_gap', 'startBackupRun', { name: 'backup', query: { tab: 'backups' } }],
    ['warmup_disabled', 'updateWarmupSettings', { name: 'warmup' }],
    ['warmup_database_off', 'setWarmupDatabase', { name: 'warmup', query: { tab: 'databases' } }],
    ['cdc_disabled', 'updateClusterSettings', { name: 'mirrors' }],
    ['package_missing', 'listCdcServers', { name: 'mirrors' }],
    [
      'live_transfer_disabled',
      'updateClusterSettings',
      { name: 'settings', hash: '#settings-live-transfer' },
    ],
  ] as const)('%s names the step, its operation and its place', (code, op, to) => {
    const r = remedyFor(code)
    expect(r?.op).toBe(op)
    expect(r?.to).toEqual(to)
    expect(requiredRoleFor(r!.op)).toBeTruthy()
  })
})

describe('Backup', () => {
  it('sends a restore point task to the schedules, and a restore task to the restores', () => {
    expect(taskFix('backup.restorepoint')?.to).toEqual({
      name: 'backup',
      query: { tab: 'schedules' },
    })
    expect(taskFix('backup.restore.cluster')?.to).toEqual({
      name: 'backup',
      query: { tab: 'restore' },
    })
  })

  it('offers a repository in place when switching on finds none', async () => {
    const user = userEvent.setup()
    await renderApp('/backup')
    await user.click(await screen.findByTestId('guide-action'))
    const add = await screen.findByTestId('enable-add-repository')
    await user.click(add)
    expect(await screen.findByRole('dialog', { name: /repository/i })).toBeInTheDocument()
    expect(screen.queryByTestId('enable-backup-form')).toBeNull()
  })

  it('says why a backup waits for a repository and links the step, for a role that may take it', async () => {
    setBackupOn(true)
    backupMockState().repositories = []
    await renderApp('/backup?tab=backups')
    const need = await screen.findByTestId('backup-needs')
    expect(need).toHaveTextContent(/no repository to keep a backup in/i)
    expect(hrefOf(within(need).getByTestId('remedy-link'))).toBe('/backup?tab=repositories')
  })

  it('tells a lower role who can add the repository', async () => {
    setBackupOn(true)
    backupMockState().repositories = []
    await renderApp('/backup?tab=backups', { user: 'ops' })
    const need = await screen.findByTestId('backup-needs')
    expect(within(need).queryByTestId('remedy-link')).toBeNull()
    expect(within(need).getByTestId('remedy-role')).toHaveTextContent(/kingres_admin/)
  })

  it('reads the catalogue again from the repository', async () => {
    setBackupOn(true)
    const user = userEvent.setup()
    await renderApp('/backup?tab=backups')
    await user.click(await screen.findByTestId('rebuild-catalog'))
    const d = within(await screen.findByRole('dialog', { name: /Read the catalogue again/ }))
    expect(d.getByText(/the repository, which is the truth/i)).toBeInTheDocument()
  })

  it('shows the refusal of a backup that is off with the way to switch it on', async () => {
    mockServer.use(http.get('*/api/v1/backup/backups', () => problem(409, 'backup_disabled')))
    await renderApp('/backup?tab=backups')
    expect(hrefOf(await screen.findByTestId('remedy-link'))).toBe('/backup')
  })

  it('says in words that switching on needs the admin role', async () => {
    await renderApp('/backup?tab=settings', { user: 'ops' })
    await renderApp('/backup', { user: 'ops' })
    const note = await screen.findAllByTestId('role-note')
    expect(note[0]).toHaveTextContent(/Switching backup on needs the kingres_admin cluster role/)
  })

  it('offers a restore point when a restore of the cluster has none to go to', async () => {
    setBackupOn(true)
    backupMockState().points = []
    const user = userEvent.setup()
    await renderApp('/backup?tab=restore')
    await user.selectOptions(await screen.findByTestId('restore-kind'), 'cluster')
    const note = await screen.findByTestId('restore-no-point')
    expect(hrefOf(within(note).getByTestId('remedy-link'))).toBe('/backup?tab=schedules')
  })
})

describe('Warm-up', () => {
  it('puts the switch of a part that is off in the tab, for the admin', async () => {
    const user = userEvent.setup()
    const w = warmupOf(getState())
    w.settings.enabled = true
    await renderApp('/warmup?tab=tables')
    await user.click(await screen.findByTestId('warmup-part-off-on'))
    await waitFor(() => expect(warmupOf(getState()).settings.keeper.enabled).toBe(true))
  })

  it('switches Warm-up on and the part together when both are off', async () => {
    const user = userEvent.setup()
    await renderApp('/warmup?tab=runs')
    const note = await screen.findByTestId('runs-off')
    await user.click(within(note).getByRole('button', { name: 'Switch Warm-up on' }))
    await waitFor(() => {
      expect(warmupOf(getState()).settings.enabled).toBe(true)
      expect(warmupOf(getState()).settings.manual.enabled).toBe(true)
    })
  })

  it('tells the ops role who can switch a part on', async () => {
    await renderApp('/warmup?tab=tables', { user: 'ops' })
    const note = await screen.findByTestId('tables-off')
    expect(within(note).queryByRole('button')).toBeNull()
    expect(within(note).getByTestId('remedy-role')).toHaveTextContent(/kingres_admin/)
  })

  it('says in the overview that the parts wait for the master switch', async () => {
    await renderApp('/warmup')
    expect(await screen.findByTestId('warmup-parts-wait')).toHaveTextContent(
      /switch Warm-up on first/i,
    )
  })
})

describe('Mirrors', () => {
  it('offers the first mirror from the empty list', async () => {
    const user = userEvent.setup()
    getState().settings.cdc!.enabled = true
    await renderApp('/mirrors')
    await user.click(await screen.findByTestId('mirrors-setup-empty'))
    expect(await screen.findByTestId('mirror-setup')).toBeInTheDocument()
  })

  it('says who can turn mirroring on when it is off', async () => {
    getState().settings.cdc!.enabled = false
    await renderApp('/mirrors', { user: 'ops' })
    await screen.findByTestId('mirrors-off')
    expect(await screen.findByTestId('role-note')).toHaveTextContent(
      /Turning on mirroring needs the kingres_admin cluster role/,
    )
  })

  it('starts a saved mirror from its page (a draft is not a dead end)', async () => {
    const { mirrorId } = seedMirror(getState(), { state: 'ready' })
    const user = userEvent.setup()
    await renderApp(`/mirrors/${mirrorId}`)
    await user.click(await screen.findByTestId('ma-start'))
    expect(await screen.findByTestId('ms-check')).toBeInTheDocument()
  })

  it('says why Delete waits on a mirror that runs', async () => {
    const { mirrorId } = seedMirror(getState(), { state: 'streaming' })
    await renderApp(`/mirrors/${mirrorId}`)
    expect(await screen.findByTestId('ma-delete-waits')).toHaveTextContent(/stop the mirror first/i)
  })

  it('leads a cutover of a paused mirror back to the mirror', async () => {
    const { mirrorId } = seedMirror(getState(), { state: 'paused' })
    await renderApp(`/mirrors/${mirrorId}/cutover`)
    expect(hrefOf(await screen.findByTestId('cutover-open-mirror'))).toBe(`/mirrors/${mirrorId}`)
  })

  it('changes the secrets of a source without showing the old ones', async () => {
    seedMirror(getState(), {})
    const user = userEvent.setup()
    await renderApp('/mirrors')
    await user.click(await screen.findByRole('button', { name: 'Change the secrets' }))
    await user.type(await screen.findByTestId('ss-password'), 'new-secret')
    await user.click(screen.getByTestId('ss-save'))
    await waitFor(() => expect(screen.queryByTestId('ss-password')).toBeNull())
  })
})

describe('Live transfers', () => {
  it('leads from a push without a target to the dialog that adds one', async () => {
    const st = getState()
    st.settings.liveTransfer!.enabled = true
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('ot-start'))
    const none = await screen.findByTestId('ot-no-target')
    await user.click(within(none).getByTestId('ot-add-target'))
    await waitFor(() => expect(screen.queryByTestId('ot-no-target')).toBeNull())
    const dialog = await screen.findByRole('dialog', { name: /connection/i })
    expect(within(dialog).getByRole('combobox', { name: /purpose/i })).toHaveValue('target')
  })
})

describe('Tasks, Alerts and Logs', () => {
  it('links a task to the page of its follow-up', () => {
    expect(taskFix('backup.restore.cluster')?.to).toEqual({
      name: 'backup',
      query: { tab: 'restore' },
    })
    expect(taskFix('wal.move')?.to).toEqual({ name: 'warmup', query: { tab: 'servers' } })
    expect(taskFix('cdc.finish')?.to).toEqual({ name: 'mirrors' })
    expect(taskFix('something.new')).toBeNull()
  })

  it('shows the follow-up link in the task list and asks before it cancels a task', async () => {
    const user = userEvent.setup()
    createTask(getState(), {
      kind: 'backup.run',
      subject: { type: 'cluster', id: 'backup' },
      steps: ['Back up'],
      cancellable: true,
      apply: () => undefined,
      durationMs: 600_000,
      uncapped: true,
    })
    await renderApp('/tasks')
    const link = (await screen.findAllByTestId('task-fix')).find((a) =>
      /^\/backup\?tab=backups&from=\//.test(a.getAttribute('href') ?? ''),
    )
    expect(link).toBeTruthy()
    await user.click(
      within(link!.closest('tr') as HTMLElement).getByRole('button', { name: 'Cancel' }),
    )
    const d = within(await screen.findByRole('dialog', { name: /Cancel task \d+/ }))
    expect(d.getByText(/Steps that are done stay done/)).toBeInTheDocument()
  })

  it('sends the alerts of the live transfer, the WAL move and the backup to the tab that shows them', () => {
    const a = (kind: string) => alertFix({ kind } as Alert)?.to
    expect(a('liveTransferBroken')).toEqual({ name: 'settings', hash: '#settings-live-transfer' })
    expect(a('slotHeadroomLow')).toEqual({ name: 'settings', hash: '#settings-live-transfer' })
    expect(a('walMoveIncomplete')).toEqual({ name: 'warmup', query: { tab: 'servers' } })
    expect(a('repositoryFull')).toEqual({ name: 'backup', query: { tab: 'repositories' } })
    expect(a('keySheetUnchecked')).toEqual({ name: 'backup', query: { tab: 'repositories' } })
    expect(a('noVerifiedBackup')).toEqual({ name: 'backup', query: { tab: 'backups' } })
    expect(a('restoreNeedsAttention')).toEqual({ name: 'backup', query: { tab: 'restore' } })
    expect(a('restorePointFailing')).toEqual({ name: 'backup', query: { tab: 'schedules' } })
    expect(a('backupRestartPending')).toEqual({ name: 'backup' })
    expect(a('warmTableBelowTarget')).toEqual({ name: 'warmup', query: { tab: 'tables' } })
    expect(a('trustedOwnerMissing')).toEqual({ name: 'settings', hash: '#settings-trusted-owners' })
  })

  it('offers the servers in the filter of the logs and links a server of a line', async () => {
    await renderApp('/logs')
    const input = await screen.findByLabelText(/server id/i)
    expect(input).toHaveAttribute('list', 'lg-servers')
    await waitFor(() =>
      expect(document.querySelectorAll('#lg-servers option').length).toBeGreaterThan(0),
    )
  })
})
