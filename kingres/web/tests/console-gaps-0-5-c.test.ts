// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Operations that the console did not call before the third review of 0.5 (branch kingres-19-0.5-mcp): the failover history of the Replication page, the fresh status of a stored LDAP
// bind password, the installed extensions of a database with the plan of a removal, the detail of a database snapshot and of a table snapshot, the detail of an anchor target and of
// a registry entry, and the failed switch-on of backup that keeps its dialog open.
import { describe, expect, it } from 'vitest'
import { createPinia } from 'pinia'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { mockConfig } from '@/mocks/state'
import { applySwitches } from '@/mocks/switches'
import { renderApp, signInAs } from './helpers'

const blocked = (b: HTMLElement) => b.getAttribute('aria-disabled') === 'true'
const failing = (status = 500) =>
  HttpResponse.json(
    { type: 'about:blank', title: 'x', status, code: 'internal_error', detail: 'it broke' },
    { status },
  )
const finished = (id: number) =>
  waitFor(async () => expect((await endpoints.getTask(id)).state).toBe('done'), { timeout: 30_000 })

describe('the failover history of the Replication page', () => {
  it('says that no failover has run yet', async () => {
    await renderApp('/replication', { user: 'viewer' })
    expect(await screen.findByTestId('failover-history-empty')).toHaveTextContent(/no failover/i)
  })

  it('lists a finished failover with its outcome and opens its report', async () => {
    mockConfig.taskDurationMs = 60
    await signInAs(createPinia())
    const task = await endpoints.failoverServer('10.0.0.12', 'hard')
    await finished(task.id)
    const user = userEvent.setup()
    await renderApp('/replication', { user: 'viewer' })
    const row = within(await screen.findByTestId(`failover-run-${task.id}`))
    expect(row.getByText(/completed/i)).toBeInTheDocument()
    expect(row.getByText(/10\.0\.0\.12/)).toBeInTheDocument()
    await user.click(row.getByTestId(`failover-run-report-${task.id}`))
    const dialog = within(await screen.findByRole('dialog'))
    expect(await dialog.findByTestId('report-summary')).toBeInTheDocument()
  })

  it('shows a failed read with a retry that reads the list again', async () => {
    const user = userEvent.setup()
    let down = true
    mockServer.use(http.get('*/api/v1/failover/reports', () => (down ? failing() : undefined)))
    await renderApp('/replication')
    const box = within(await screen.findByTestId('failover-history-error'))
    expect(await box.findByRole('alert')).toBeInTheDocument()
    down = false
    await user.click(box.getByRole('button', { name: /try again/i }))
    expect(await screen.findByTestId('failover-history-empty')).toBeInTheDocument()
  })
})

describe('the fresh status of a stored LDAP bind password', () => {
  const store = () =>
    endpoints.setLdapBindSecret('dir', {
      password: 'a-password',
      servers: ['ldap.example.org'],
      bindDn: 'cn=svc,dc=example,dc=org',
      acknowledgeClearPassword: true,
    })
  const open = async () => {
    const user = userEvent.setup()
    await signInAs(createPinia())
    await store()
    await renderApp('/security')
    await user.click(await screen.findByRole('tab', { name: 'Network access' }))
    return user
  }

  it('reads the servers on request and shows the state of each of them', async () => {
    const user = await open()
    const row = within(await screen.findByTestId('secret-dir'))
    expect(screen.queryByTestId('secret-status-dir')).toBeNull()
    await user.click(row.getByTestId('secret-check-dir'))
    const status = within(await screen.findByTestId('secret-status-dir'))
    expect(status.getByText(/read from the servers just now/i)).toBeInTheDocument()
    expect(status.getAllByRole('listitem').length).toBe(getState().servers.length)
  })

  it('shows the problem when the read fails and keeps the list', async () => {
    const user = await open()
    mockServer.use(http.get('*/api/v1/settings/ldap-bind-secrets/dir', () => failing()))
    await user.click(await screen.findByTestId('secret-check-dir'))
    expect(await screen.findByTestId('secret-check-error')).toHaveTextContent(/it broke|wrong/i)
    expect(screen.getByTestId('secret-dir')).toBeInTheDocument()
  })
})

describe('the installed extensions of a database and the plan of a removal', () => {
  const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())

  it('lists what the servers report and plans a removal that nothing blocks', async () => {
    const user = userEvent.setup()
    await renderApp('/databases/reports?tab=extensions')
    const table = within(await screen.findByTestId('installed-table'))
    const row = within(table.getByTestId('installed-fixture_types'))
    await user.click(row.getByTestId('installed-plan-fixture_types'))
    expect(await screen.findByTestId('installed-plan-result-fixture_types')).toHaveTextContent(
      /can be removed/i,
    )
    // read only: the extension is still installed
    expect((await endpoints.listDatabaseExtensions('reports')).items.map((e) => e.name)).toContain(
      'fixture_types',
    )
  })

  it('names the dependents that stop a removal', async () => {
    sw('extensions=dependents')
    const user = userEvent.setup()
    await renderApp('/databases/reports?tab=extensions')
    await user.click(await screen.findByTestId('installed-plan-fixture_types'))
    expect(await screen.findByTestId('installed-dependents')).toHaveTextContent(
      'column public.exports.owner_email',
    )
    expect(screen.getByTestId('installed-plan-result-fixture_types')).toHaveTextContent(
      /1 object depends/i,
    )
  })

  it('is a button that kingres_admin may press and the other roles see disabled', async () => {
    await renderApp('/databases/reports?tab=extensions', { user: 'ops' })
    const button = await screen.findByTestId('installed-plan-fixture_types')
    expect(blocked(button)).toBe(true)
    expect(button).toHaveAccessibleDescription(/kingres_admin/)
  })

  it('shows a failed plan and a failed list', async () => {
    const user = userEvent.setup()
    mockServer.use(
      http.delete('*/api/v1/databases/reports/extensions/fixture_types', () => failing()),
    )
    await renderApp('/databases/reports?tab=extensions')
    await user.click(await screen.findByTestId('installed-plan-fixture_types'))
    expect(await screen.findByTestId('installed-plan-error')).toBeInTheDocument()
    expect(screen.queryByTestId('installed-plan-result-fixture_types')).toBeNull()
  })

  it('shows a failed list with a retry', async () => {
    const user = userEvent.setup()
    let down = true
    mockServer.use(
      http.get('*/api/v1/databases/reports/extensions', () => (down ? failing() : undefined)),
    )
    await renderApp('/databases/reports?tab=extensions')
    const box = within(await screen.findByTestId('installed-error'))
    down = false
    await user.click(box.getByRole('button', { name: /try again/i }))
    expect(await screen.findByTestId('installed-table')).toBeInTheDocument()
  })
})

describe('the detail of a snapshot', () => {
  it('opens a database snapshot with the extensions at the closure, and shows a failed read', async () => {
    mockConfig.taskDurationMs = 60
    await signInAs(createPinia())
    await endpoints.updateCloneSnapshotSettings({ databaseSnapshots: { enabled: true } })
    await endpoints
      .installDatabaseExtension('shop', { name: 'fixture_types' })
      .then((t) => finished(t.id))
    const task = await endpoints.createDatabaseSnapshot('shop', {
      label: 'weekly',
      acknowledgeClosure: true,
      expectedClosedSecondsMax: 10,
    })
    await finished(task.id)
    const user = userEvent.setup()
    await renderApp('/databases/shop?tab=snapshots', { user: 'viewer' })
    await user.click(await screen.findByTestId('snapshot-detail-1', {}, { timeout: 30_000 }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(await dialog.findByTestId('snapshot-detail-state')).toHaveTextContent('ready')
    expect(dialog.getByTestId('snapshot-detail-topology')).toHaveTextContent(/catalog term/i)
    expect(dialog.getByTestId('snapshot-detail-extensions')).toHaveTextContent(/fixture_types/)
    await user.click(dialog.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('dialog')).toBeNull()

    mockServer.use(http.get('*/api/v1/databases/shop/snapshots/1', () => failing()))
    await user.click(screen.getByTestId('snapshot-detail-1'))
    expect(await within(await screen.findByRole('dialog')).findByRole('alert')).toBeInTheDocument()
  })

  it('opens a table snapshot', async () => {
    mockConfig.taskDurationMs = 60
    await signInAs(createPinia())
    await endpoints.updateCloneSnapshotSettings({ tableSnapshots: { enabled: true } })
    const task = await endpoints.createTableSnapshot('shop', 'public', 'notes', { label: 'before' })
    await finished(task.id)
    const user = userEvent.setup()
    await renderApp('/databases/shop/tables/public/notes', { user: 'viewer' })
    await user.click(await screen.findByTestId('tsnap-detail-1', {}, { timeout: 30_000 }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(await dialog.findByTestId('tsnap-detail-state')).toHaveTextContent('ready')
    expect(dialog.getByTestId('tsnap-detail')).toHaveTextContent('public.notes')
    expect(dialog.getByTestId('tsnap-detail-copy')).toBeInTheDocument()
  })
})

describe('the detail of an anchor target and of a registry entry', () => {
  it('opens an anchor target: the configuration, the credentials only as stored or not', async () => {
    await signInAs(createPinia())
    const t = await endpoints.createLedgerAnchorTarget({
      kind: 'worm',
      name: 'vault',
      enabled: true,
      config: { region: 'eu-west-1', bucket: 'bbb' },
      credentials: { accessKeyId: 'AKIA-SECRET', secretAccessKey: 'hunter2' },
    })
    const user = userEvent.setup()
    await renderApp('/ledger?tab=anchoring&db=shop', { user: 'viewer' })
    await user.click(await screen.findByTestId(`target-detail-${t.id}`))
    const dialog = within(await screen.findByRole('dialog'))
    const detail = within(await dialog.findByTestId('anchor-detail'))
    expect(detail.getByText('vault')).toBeInTheDocument()
    expect(detail.getByTestId('anchor-detail-config')).toHaveTextContent('eu-west-1')
    expect(detail.getByText(/stored \(never shown\)/i)).toBeInTheDocument()
    expect(document.body.textContent).not.toMatch(/hunter2|AKIA-SECRET/)
  })

  it('shows a failed read of an anchor target with a retry in the dialog', async () => {
    await signInAs(createPinia())
    const t = await endpoints.createLedgerAnchorTarget({
      kind: 'worm',
      name: 'vault',
      config: { region: 'eu-west-1', bucket: 'bbb' },
    })
    mockServer.use(http.get(`*/api/v1/ledger/anchor-targets/${t.id}`, () => failing()))
    const user = userEvent.setup()
    await renderApp('/ledger?tab=anchoring&db=shop')
    await user.click(await screen.findByTestId(`target-detail-${t.id}`))
    expect(await within(await screen.findByRole('dialog')).findByRole('alert')).toBeInTheDocument()
  })

  it('opens an entry of the registry from the cluster list', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/extensions', { user: 'viewer' })
    await user.click(await screen.findByTestId('reg-detail-fixture_types'))
    const dialog = within(await screen.findByRole('dialog'))
    const entry = within(await dialog.findByTestId('extension-entry'))
    expect(entry.getByTestId('extension-entry-status')).toHaveTextContent(/supported/i)
    expect(entry.getByText(/preload library/i)).toBeInTheDocument()
  })

  it('shows a refused entry with its reason', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/extensions')
    const refused = (await endpoints.listExtensionCatalog()).items.find(
      (e) => e.status === 'refused',
    )
    expect(refused).toBeDefined()
    await user.click(await screen.findByTestId(`reg-detail-${refused!.name}`))
    const dialog = within(await screen.findByRole('dialog'))
    expect(await dialog.findByTestId('extension-entry-reason')).toBeInTheDocument()
  })
})

describe('a failed switch-on of backup', () => {
  it('shows the problem, keeps the dialog open and ends the busy state', async () => {
    const user = userEvent.setup()
    await renderApp('/backup')
    await endpoints.createBackupRepository({
      name: 'main',
      kind: 'directory',
      directory: '/var/lib/kingres/repositories/main',
    })
    mockServer.use(http.post('*/api/v1/backup/enable', () => failing()))
    await user.click(await screen.findByTestId('enable-backup'))
    const dialog = within(await screen.findByRole('dialog', { name: /switch backup on/i }))
    await user.click(dialog.getByLabelText(/only around the backups/i))
    await user.click(dialog.getByLabelText(/every instance is reloaded now/i))
    const send = dialog.getByRole('button', { name: /^switch backup on$/i })
    await user.click(send)
    expect(await dialog.findByRole('alert')).toHaveTextContent(/it broke|wrong/i)
    expect(screen.getByRole('dialog', { name: /switch backup on/i })).toBeInTheDocument()
    await waitFor(() => expect(send).not.toBeDisabled())
    expect(dialog.getByRole('button', { name: /^cancel$/i })).not.toBeDisabled()
  })

  it('shows the problem of a lost connection the same way', async () => {
    const user = userEvent.setup()
    await renderApp('/backup')
    await endpoints.createBackupRepository({
      name: 'main',
      kind: 'directory',
      directory: '/var/lib/kingres/repositories/main',
    })
    mockServer.use(http.post('*/api/v1/backup/enable', () => HttpResponse.error()))
    await user.click(await screen.findByTestId('enable-backup'))
    const dialog = within(await screen.findByRole('dialog', { name: /switch backup on/i }))
    await user.click(dialog.getByLabelText(/only around the backups/i))
    await user.click(dialog.getByLabelText(/every instance is reloaded now/i))
    const send = dialog.getByRole('button', { name: /^switch backup on$/i })
    await user.click(send)
    expect(await dialog.findByRole('alert')).toBeInTheDocument()
    await waitFor(() => expect(send).not.toBeDisabled())
  })
})
