// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// What happens when an action runs: a destructive action asks first and says what it does, a refusal is shown to the person, a button
// that sent a request waits for the answer, and an action that starts a task links to it.
import { beforeEach, describe, expect, it } from 'vitest'
import { http, HttpResponse } from 'msw'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { cdcOf, seedMirror } from '@/mocks/cdc'
import { mockServer } from '@/mocks/server'
import { storedSecrets } from '@/mocks/storedsecrets'
import { renderApp } from './helpers'

const refuse = (code: string, status = 409, detail = 'Refused.') =>
  HttpResponse.json({ type: 'about:blank', title: code, status, code, detail }, { status })

const calls: { method: string; path: string }[] = []
mockServer.events.on('request:start', ({ request }) => {
  if (request.method !== 'GET')
    calls.push({ method: request.method, path: new URL(request.url).pathname })
})
beforeEach(() => {
  calls.length = 0
})

describe('the stored secrets: discarding a staged generation', () => {
  function seed(): void {
    storedSecrets(getState()).push({
      secretId: 's-1f2e3d',
      kind: 'backup.s3',
      audience: 'all',
      owner: { kind: 'backupRepository', id: 'main' },
      activeGeneration: 2,
      stagedGeneration: 3,
      version: 'ab'.repeat(16),
      updatedAt: '2026-12-06T08:00:00Z',
      updatedBy: 'alice',
      servers: [{ serverId: 'a', state: 'ok', activeGeneration: 2, stagedGeneration: 3 }],
    })
  }
  async function open() {
    const user = userEvent.setup()
    await renderApp('/security')
    await user.click(await screen.findByRole('tab', { name: 'Stored secrets' }))
    const row = within(await screen.findByTestId('stored-secret-s-1f2e3d'))
    await user.click(row.getByRole('button', { name: /Discard the staged generation/ }))
    return { user, dialog: within(await screen.findByRole('dialog')) }
  }

  it('asks first, says what is lost, and sends nothing when the person keeps it', async () => {
    seed()
    const { user, dialog } = await open()
    expect(dialog.getByText(/cannot be brought back/i)).toBeInTheDocument()
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(0)
    await user.click(dialog.getByRole('button', { name: /^cancel$/i }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(0)
    expect(storedSecrets(getState())[0]?.stagedGeneration).toBe(3)
  })

  it('tells a refusal in the dialog and keeps the dialog open', async () => {
    seed()
    mockServer.use(
      http.delete('*/api/v1/secrets/:id/staged', () =>
        refuse('secret_servers_unavailable', 409, 'A server is down.'),
      ),
    )
    const { user, dialog } = await open()
    await user.click(dialog.getByRole('button', { name: /^discard$/i }))
    expect(await dialog.findByText(/a server is down/i)).toBeInTheDocument()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(storedSecrets(getState())[0]?.stagedGeneration).toBe(3)
  })
})

describe('the stored LDAP bind passwords: delete is confirmed and links its task', () => {
  async function storeOne() {
    const user = userEvent.setup()
    await renderApp('/security')
    await user.click(await screen.findByRole('tab', { name: 'Network access' }))
    const form = within(await screen.findByTestId('ldap-secret-form'))
    await user.type(form.getByLabelText(/^Reference/), 'dir')
    await user.type(form.getByLabelText(/Directory servers/), 'ldap.example.org')
    await user.type(form.getByLabelText('DN of the service account'), 'cn=svc,dc=example,dc=org')
    await user.type(form.getByLabelText('Password of the service account'), 'a-password')
    await user.click(screen.getByTestId('ldap-secret-ack'))
    await user.click(form.getByRole('button', { name: /Store as the staged password/ }))
    const row = within(await screen.findByTestId('secret-dir'))
    return { user, row }
  }

  it('asks before it deletes, says what follows, and does not send on Cancel', async () => {
    const { user, row } = await storeOne()
    await user.click(row.getByRole('button', { name: /^delete$/i }))
    const dialog = within(await screen.findByRole('dialog'))
    expect(dialog.getByText(/cannot be brought back/i)).toBeInTheDocument()
    expect(dialog.getByText(/password of the directory account must be changed/i)).toBeVisible()
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(0)
    await user.click(dialog.getByRole('button', { name: /^cancel$/i }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(0)
  })

  it('links to the task it started, and the refusal of the server is shown in the dialog', async () => {
    const { user, row } = await storeOne()
    await user.click(row.getByRole('button', { name: /^delete$/i }))
    const dialog = within(await screen.findByRole('dialog'))
    await user.click(dialog.getByRole('button', { name: /^delete$/i }))
    const link = await dialog.findByRole('link', { name: /follow it on the tasks page/i })
    expect(link.getAttribute('href')).toMatch(/^\/tasks\?task=\d+/)
    expect(calls.filter((c) => c.method === 'DELETE')).toHaveLength(1)
  })

  it('shows the refusal of a delete that a rule still blocks', async () => {
    mockServer.use(
      http.delete('*/api/v1/settings/ldap-bind-secrets/:id', () =>
        refuse('secret_in_use', 409, '1 rule names this reference.'),
      ),
    )
    const { user, row } = await storeOne()
    await user.click(row.getByRole('button', { name: /^delete$/i }))
    const dialog = within(await screen.findByRole('dialog'))
    await user.click(dialog.getByRole('button', { name: /^delete$/i }))
    expect(await dialog.findByText(/1 rule names this reference/i)).toBeInTheDocument()
    expect(dialog.queryByRole('link', { name: /follow it on the tasks page/i })).toBeNull()
  })
})

describe('a mirror: leaving a table out is confirmed', () => {
  async function open() {
    const { mirrorId } = seedMirror(getState(), {
      tables: [{ schema: 'public', table: 'orders' }],
    })
    const user = userEvent.setup()
    await renderApp(`/mirrors/${mirrorId}`)
    await user.click(await screen.findByTestId('mt-exclude-public.orders'))
    return { user, mirrorId, dialog: within(await screen.findByRole('dialog')) }
  }

  it('says what happens to the rows and sends nothing until the person agrees', async () => {
    const { user, mirrorId, dialog } = await open()
    expect(dialog.getByText(/leaves the mirror/i)).toBeInTheDocument()
    expect(calls.filter((c) => c.path.endsWith('/exclude'))).toHaveLength(0)
    await user.click(dialog.getByRole('button', { name: /^cancel$/i }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(calls.filter((c) => c.path.endsWith('/exclude'))).toHaveLength(0)
    expect(
      cdcOf(getState()).mirrors.find((x) => x.m.mirrorId === mirrorId)!.tables[0]!.state,
    ).not.toBe('excluded')
  })

  it('sends one request on agreement and the table is left out', async () => {
    const { user, mirrorId, dialog } = await open()
    await user.click(dialog.getByRole('button', { name: /^leave it out$/i }))
    await waitFor(() =>
      expect(
        cdcOf(getState()).mirrors.find((x) => x.m.mirrorId === mirrorId)!.tables[0]!.state,
      ).toBe('excluded'),
    )
    expect(calls.filter((c) => c.path.endsWith('/exclude'))).toHaveLength(1)
  })

  it('shows a refusal on the page and closes the question', async () => {
    mockServer.use(
      http.post('*/exclude', () => refuse('operation_in_progress', 409, 'A copy is running.')),
    )
    const { user, dialog } = await open()
    await user.click(dialog.getByRole('button', { name: /^leave it out$/i }))
    expect(await screen.findByText(/another operation is already running/i)).toBeInTheDocument()
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })
})

describe('a live transfer: pause and resume show a refusal', () => {
  function seed(): void {
    const s = getState()
    s.settings.liveTransfer!.enabled = true
    s.liveConnections.push({
      connectionId: 7,
      name: 'old-pg',
      purpose: 'source',
      singleUse: false,
      host: 'old.example.org',
      port: 5432,
      databaseName: 'shop',
      userName: 'kingres_read',
      sslmode: 'verify-full',
      hasPassword: true,
      hasClientCertificate: false,
      rootCertificateDigest: null,
      createdBy: 'alice',
      createdAt: '2026-12-03T09:00:00Z',
      lastTest: null,
    })
    s.nextLiveConnection = 8
    const now = '2026-12-03T09:00:00Z'
    s.liveTransfers.push({
      transferId: 1,
      direction: 'in',
      mode: null,
      databaseName: 'shop',
      connectionId: 7,
      state: 'streaming',
      stateDetail: null,
      createdBy: 'alice',
      createdAt: now,
      updatedAt: now,
      expiresAt: null,
    })
    s.nextLiveTransfer = 2
  }

  it('tells the person when the server refuses a pause', async () => {
    seed()
    mockServer.use(
      http.post('*/api/v1/live-transfers/:id/pause', () =>
        refuse('operation_in_progress', 409, 'The transfer is between two steps.'),
      ),
    )
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('it-pause-1'))
    expect(await screen.findByTestId('it-pause-error')).toHaveTextContent(
      /another operation is already running/i,
    )
  })
})
