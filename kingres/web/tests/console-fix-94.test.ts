// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Fixes of the review of pull request 94 (console): the lineages of the backups beyond the first page, the edit of a connection that logs in with a
// client certificate, the first tab of the Security page once the role is known, the restore of the preferred primaries, and the small ones.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { backupMockState, setBackupOn } from '@/mocks/backup'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import SecurityPage from '@/pages/SecurityPage.vue'
import { useSessionStore } from '@/stores/session'
import { upgradeOf } from '@/mocks/upgrade'
import { http, HttpResponse } from 'msw'
import { cdcOf, seedMirror } from '@/mocks/cdc'
import { renderApp, renderComponent } from './helpers'

const puts: Record<string, unknown>[] = []
mockServer.events.on('request:start', async ({ request }) => {
  if (request.method === 'PUT' && /transfer-connections\/7$/.test(new URL(request.url).pathname))
    puts.push(JSON.parse(await request.clone().text()) as Record<string, unknown>)
})

describe('the lineages of the backups', () => {
  it('loads the lineages after the first 50 with Load more', async () => {
    setBackupOn(true)
    const m = backupMockState()
    for (let id = 3; id <= 62; id++)
      m.backups.push({ ...m.backups[0]!, id: 100 + id, lineageId: id, label: `L${id}` })
    const user = userEvent.setup()
    await renderApp('/backup?tab=backups')
    const lineages = within(await screen.findByTestId('backup-lineages'))
    expect(await lineages.findByTestId('lineage-1')).toBeInTheDocument()
    expect(lineages.queryByTestId('lineage-62')).toBeNull()
    await user.click(lineages.getByTestId('lineages-more'))
    expect(await lineages.findByTestId('lineage-62')).toBeInTheDocument()
    expect(lineages.queryByTestId('lineages-more')).toBeNull()
  })
})

describe('a connection that logs in with a client certificate', () => {
  it('is moved with the certificate and its key, not a password', async () => {
    const s = getState()
    s.settings.liveTransfer!.enabled = true
    s.liveConnections.push({
      connectionId: 7,
      name: 'cert-1',
      purpose: 'target',
      singleUse: false,
      host: 'db.example.org',
      port: 5432,
      databaseName: 'app',
      userName: 'kingres_push',
      sslmode: 'verify-full',
      hasPassword: false,
      hasClientCertificate: true,
      rootCertificateDigest: null,
      createdBy: 'alice',
      createdAt: '2026-12-03T09:00:00Z',
      lastTest: null,
    })
    s.nextLiveConnection = 8
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('tc-edit-cert-1'))
    const d = within(await screen.findByRole('dialog'))
    expect(d.queryByLabelText(/^password/i)).toBeNull()
    await user.clear(d.getByLabelText(/^host/i))
    await user.type(d.getByLabelText(/^host/i), 'db2.example.org')
    await user.click(d.getByTestId('tc-edit-save'))
    expect(await d.findByText(/certificate and its key are given again/i)).toBeInTheDocument()
    expect(puts).toHaveLength(0)
    await user.type(d.getByTestId('tc-edit-client-certificate'), 'CERT')
    await user.type(d.getByTestId('tc-edit-client-key'), 'KEY')
    await user.click(d.getByTestId('tc-edit-save'))
    await waitFor(() => expect(puts).toHaveLength(1))
    expect(puts[0]).toEqual({
      host: 'db2.example.org',
      clientCertificate: 'CERT',
      clientKey: 'KEY',
    })
  })
})

describe('the Security page', () => {
  it('picks its first tab again when the role becomes known after the page was made', async () => {
    const { pinia } = await renderComponent(SecurityPage, {}, { user: 'ops' })
    expect(await screen.findByRole('tab', { name: /stored secrets/i })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    const store = useSessionStore(pinia)
    // The role was not known when the page was made: no section, nothing rendered; then it arrives.
    const known = store.session!
    store.session = { ...known, clusterRoles: [] }
    await waitFor(() => expect(screen.queryByRole('tab')).toBeNull())
    expect(screen.queryByRole('tabpanel')).toBeNull()
    store.session = { ...known, clusterRoles: ['kingres_admin'] }
    expect(await screen.findByRole('tab', { name: /^roles$/i })).toHaveAttribute(
      'aria-selected',
      'true',
    )
  })
})

describe('the restore of the preferred primaries after an upgrade', () => {
  it('says there is nothing to restore when every group is on its preferred server', async () => {
    const u = upgradeOf(getState())
    u.state = 'mixed'
    u.target = '0.3.0'
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    const banner = await screen.findByTestId('upgrade-mixed')
    await user.click(within(banner).getByTestId('upgrade-restore-primaries'))
    const dialog = within(await screen.findByRole('dialog'))
    expect(await dialog.findByTestId('upgrade-nothing-to-restore')).toBeInTheDocument()
    expect(dialog.getByRole('button', { name: /^restore$/i })).toBeDisabled()
  })
})

describe('the recovery panel of a mirror', () => {
  it('does not take a failed read of the servers for "no driver"', async () => {
    const { mirrorId } = seedMirror(getState(), { kind: 'mysql' })
    expect(cdcOf(getState()).mirrors.length).toBeGreaterThan(0)
    mockServer.use(
      http.get('*/api/v1/cdc/servers', () =>
        HttpResponse.json(
          { type: 'about:blank', title: 'unavailable', status: 503, code: 'service_unavailable' },
          { status: 503, headers: { 'Content-Type': 'application/problem+json' } },
        ),
      ),
    )
    await renderApp(`/mirrors/${mirrorId}`)
    const panel = within(await screen.findByTestId('mirror-recovery'))
    expect(await panel.findByTestId('mirror-servers-error')).toBeInTheDocument()
    expect(panel.queryByTestId('mirror-driver-none')).toBeNull()
  })
})
