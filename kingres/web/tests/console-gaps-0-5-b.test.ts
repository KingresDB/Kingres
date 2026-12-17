// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Three more operations that the console did not call before the review of 0.5 (branch kingres-19-0.5-mcp): the start of a new epoch of the
// aggregate log of a database, the change of the settings of a mirror that is not running, and the change of a connection to another server
// (the password is given again when the host, the port or the user changes).
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { cdcOf, seedMirror } from '@/mocks/cdc'
import { mockServer } from '@/mocks/server'
import { endpoints } from '@/api/endpoints'
import { renderApp } from './helpers'

type Sent = { method: string; path: string; body: Record<string, unknown> }
const sent: Sent[] = []
mockServer.events.on('request:start', async ({ request }) => {
  if (request.method !== 'PUT' && request.method !== 'POST') return
  const text = await request.clone().text()
  sent.push({
    method: request.method,
    path: new URL(request.url).pathname,
    body: text ? (JSON.parse(text) as Record<string, unknown>) : {},
  })
})
beforeEach(() => {
  sent.length = 0
})
const sentTo = (method: string, path: RegExp) =>
  sent.filter((s) => s.method === method && path.test(s.path))
const blocked = (b: HTMLElement) => b.getAttribute('aria-disabled') === 'true'
const HEAD = `7:${'ab'.repeat(32)}`

describe('the start of a new epoch of the aggregate log', () => {
  // The witness is added once, by kingres_admin (the only role that may); later renders in the same test keep it.
  const open = async (user = 'admin', seed = true) => {
    await renderApp('/ledger?tab=witnesses&db=shop', { user })
    if (!seed) return within(await screen.findByTestId('epoch-card'))
    await endpoints.addLedgerWitness({
      name: 'alpha',
      submissionUrl: 'https://w1.example/witness',
      vkey: 'w1.example/log+0123abc1+BAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8g',
      operator: 'operator 1',
      enabled: true,
    })
    return within(await screen.findByTestId('epoch-card'))
  }

  it('is a button that kingres_admin may press and the other roles see disabled with the reason', async () => {
    const card = await open()
    expect(blocked(await card.findByTestId('epoch-start'))).toBe(false)
    document.body.innerHTML = ''
    for (const user of ['viewer', 'ops']) {
      const card = await open(user, false)
      const button = await card.findByTestId('epoch-start')
      expect(blocked(button), user).toBe(true)
      expect(button).toHaveAccessibleDescription(/kingres_admin/)
      document.body.innerHTML = ''
    }
  })

  it('asks for the head while the policy has no threshold, then sends kind, reason, confirm and confirmHead', async () => {
    const user = userEvent.setup()
    const card = await open()
    await user.click(await card.findByTestId('epoch-start'))
    const d = within(await screen.findByRole('dialog'))
    await user.selectOptions(d.getByLabelText(/what happened/i), 'other')
    await user.type(d.getByLabelText(/^reason/i), 'a new key of the log')
    await user.type(d.getByLabelText(/type the name of the database/i), 'shop')
    await user.click(d.getByTestId('epoch-start-ok'))
    expect(await d.findByText(/the head is required/i)).toBeInTheDocument()
    expect(sentTo('POST', /aggregate-epoch$/)).toHaveLength(0)

    await user.type(d.getByLabelText(/^head to close/i), 'not-a-head')
    await user.click(d.getByTestId('epoch-start-ok'))
    expect(await d.findByText(/root in 64 hex digits/i)).toBeInTheDocument()
    expect(sentTo('POST', /aggregate-epoch$/)).toHaveLength(0)

    await user.clear(d.getByLabelText(/^head to close/i))
    await user.type(d.getByLabelText(/^head to close/i), HEAD)
    await user.click(d.getByTestId('epoch-start-ok'))
    await waitFor(() => expect(sentTo('POST', /aggregate-epoch$/)).toHaveLength(1))
    expect(sentTo('POST', /aggregate-epoch$/)[0]!.body).toEqual({
      kind: 'other',
      reason: 'a new key of the log',
      confirm: 'shop',
      confirmHead: HEAD,
    })
  })

  it('says which witnesses recorded the statement and shows the new epoch after the card was read again', async () => {
    const user = userEvent.setup()
    const card = await open()
    expect(await card.findByTestId('epoch-facts')).toHaveTextContent(/Epoch\s*1/)
    await user.click(await card.findByTestId('epoch-start'))
    const d = within(await screen.findByRole('dialog'))
    await user.type(d.getByLabelText(/^reason/i), 'the system database was restored')
    await user.type(d.getByLabelText(/type the name of the database/i), 'shop')
    await user.type(d.getByLabelText(/^head to close/i), HEAD)
    await user.click(d.getByTestId('epoch-start-ok'))
    expect(await card.findByTestId('epoch-notice')).toHaveTextContent(
      /new epoch 2.*1 witness\(es\) recorded the closing statement, 0 did not/,
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    await waitFor(() => expect(card.getByTestId('epoch-facts')).toHaveTextContent(/Epoch\s*2/))
    expect(sentTo('POST', /aggregate-epoch$/)[0]!.body.kind).toBe('restore')
  })

  it('keeps the dialog open and says why when the server refuses', async () => {
    const user = userEvent.setup()
    mockServer.use(
      http.post('*/api/v1/databases/:db/ledger/aggregate-epoch', () =>
        HttpResponse.json(
          {
            type: 'about:blank',
            title: 'The epoch was refused',
            status: 409,
            code: 'ledger_epoch_refused',
            detail:
              'no head is held by as many witnesses as the policy needs. Nothing was changed.',
          },
          { status: 409, headers: { 'content-type': 'application/problem+json' } },
        ),
      ),
    )
    const card = await open()
    await user.click(await card.findByTestId('epoch-start'))
    const d = within(await screen.findByRole('dialog'))
    await user.type(d.getByLabelText(/^reason/i), 'restore')
    await user.type(d.getByLabelText(/type the name of the database/i), 'shop')
    await user.type(d.getByLabelText(/^head to close/i), HEAD)
    await user.click(d.getByTestId('epoch-start-ok'))
    expect(await d.findByText(/nothing was changed/i)).toBeInTheDocument()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
  })
})

describe('the settings of a mirror', () => {
  it('is a button for kingres_admin, in the states draft, ready and paused only', async () => {
    const draft = seedMirror(getState(), { state: 'draft' })
    const live = seedMirror(getState(), { state: 'streaming' })
    await renderApp(`/mirrors/${draft.mirrorId}`)
    expect(blocked(await screen.findByTestId('mirror-edit-open'))).toBe(false)
    document.body.innerHTML = ''
    await renderApp(`/mirrors/${live.mirrorId}`)
    const button = await screen.findByTestId('mirror-edit-open')
    expect(blocked(button)).toBe(true)
    expect(button).toHaveAccessibleDescription(/draft, ready or paused/)
    document.body.innerHTML = ''
    await renderApp(`/mirrors/${draft.mirrorId}`, { user: 'ops' })
    const ops = await screen.findByTestId('mirror-edit-open')
    expect(blocked(ops)).toBe(true)
    expect(ops).toHaveAccessibleDescription(/kingres_admin/)
  })

  it('is prefilled, sends only what changed and shows it afterwards', async () => {
    const { mirrorId } = seedMirror(getState(), { state: 'ready' })
    const rec = cdcOf(getState()).mirrors.find((x) => x.m.mirrorId === mirrorId)!
    const options = { ...rec.m.options }
    const user = userEvent.setup()
    await renderApp(`/mirrors/${mirrorId}`)
    await user.click(await screen.findByTestId('mirror-edit-open'))
    const d = within(await screen.findByRole('dialog'))
    expect(d.getByLabelText(/case of the names/i)).toHaveValue(rec.m.nameCase)
    expect(d.getByLabelText(/when a table is blocked/i)).toHaveValue(rec.m.onBlockedTable)
    expect(d.getByLabelText(/the first copy/i)).toHaveValue(rec.m.snapshotMode)
    expect(d.getByTestId('mirror-edit-save')).toBeDisabled()
    await user.selectOptions(d.getByLabelText(/when a table is blocked/i), 'skip')
    await user.selectOptions(d.getByLabelText(/the first copy/i), 'initial')
    await user.click(d.getByTestId('mirror-edit-save'))
    await waitFor(() => expect(sentTo('PUT', /\/cdc\/mirrors\/\d+$/)).toHaveLength(1))
    expect(sentTo('PUT', /\/cdc\/mirrors\/\d+$/)[0]!.body).toEqual({
      onBlockedTable: 'skip',
      snapshotMode: 'initial',
    })
    expect(await screen.findByTestId('mirror-edit-saved')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(rec.m.onBlockedTable).toBe('skip')
    expect(rec.m.snapshotMode).toBe('initial')
    expect(rec.m.options).toEqual(options)
    // The dialog opens again with what was saved.
    await user.click(screen.getByTestId('mirror-edit-open'))
    const again = within(await screen.findByRole('dialog'))
    await waitFor(() => expect(again.getByLabelText(/the first copy/i)).toHaveValue('initial'))
    expect(again.getByLabelText(/when a table is blocked/i)).toHaveValue('skip')
  })

  it('says why a running mirror is refused when the server answers 409 mirror_active', async () => {
    const { mirrorId } = seedMirror(getState(), { state: 'ready' })
    const rec = cdcOf(getState()).mirrors.find((x) => x.m.mirrorId === mirrorId)!
    const user = userEvent.setup()
    await renderApp(`/mirrors/${mirrorId}`)
    await user.click(await screen.findByTestId('mirror-edit-open'))
    const d = within(await screen.findByRole('dialog'))
    rec.m.state = 'streaming' // started elsewhere while the dialog was open
    await user.selectOptions(d.getByLabelText(/case of the names/i), 'exact')
    await user.click(d.getByTestId('mirror-edit-save'))
    expect(await d.findByText(/pause it first/i)).toBeInTheDocument()
    expect(rec.m.nameCase).not.toBe('exact')
  })
})

describe('the change of a connection to another server', () => {
  function seed(rootCertificateDigest: string | null = null) {
    const s = getState()
    s.settings.liveTransfer!.enabled = true
    s.liveConnections.push({
      connectionId: 4,
      name: 'push-1',
      purpose: 'target',
      singleUse: false,
      host: 'db.example.org',
      port: 5432,
      databaseName: 'app',
      userName: 'kingres_push',
      sslmode: 'verify-full',
      hasPassword: true,
      hasClientCertificate: false,
      rootCertificateDigest,
      createdBy: 'alice',
      createdAt: '2026-12-03T09:00:00Z',
      lastTest: { at: '2026-12-03T09:00:00Z', code: 'ok', serverVersion: 170000 },
    })
    s.nextLiveConnection = 5
  }
  const row = async () => within(await screen.findByTestId('tc-row-push-1'))

  it('is a button for kingres_admin only', async () => {
    seed()
    await renderApp('/settings', { user: 'ops' })
    const button = (await row()).getByTestId('tc-edit-push-1')
    expect(blocked(button)).toBe(true)
    expect(button).toHaveAccessibleDescription(/kingres_admin/)
    document.body.innerHTML = ''
    await renderApp('/settings')
    expect(blocked((await row()).getByTestId('tc-edit-push-1'))).toBe(false)
  })

  it('is prefilled, keeps the stored password when the place does not change and forgets the test', async () => {
    seed()
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await row()).getByTestId('tc-edit-push-1'))
    const d = within(await screen.findByRole('dialog'))
    expect(d.getByLabelText(/^host/i)).toHaveValue('db.example.org')
    expect(d.getByLabelText(/^port/i)).toHaveValue('5432')
    expect(d.getByLabelText(/^database/i)).toHaveValue('app')
    expect(d.getByLabelText(/^user/i)).toHaveValue('kingres_push')
    expect(d.getByLabelText(/^password/i)).toHaveValue('')
    expect(d.queryByTestId('tc-edit-reenter')).not.toBeInTheDocument()
    await user.clear(d.getByLabelText(/^database/i))
    await user.type(d.getByLabelText(/^database/i), 'billing')
    await user.selectOptions(d.getByLabelText(/check the certificate/i), 'verify-ca')
    await user.click(d.getByTestId('tc-edit-save'))
    await waitFor(() => expect(sentTo('PUT', /transfer-connections\/4$/)).toHaveLength(1))
    expect(sentTo('PUT', /transfer-connections\/4$/)[0]!.body).toEqual({
      databaseName: 'billing',
      sslmode: 'verify-ca',
    })
    const after = await screen.findByTestId('tc-row-push-1')
    await waitFor(() => expect(after).toHaveTextContent('kingres_push@db.example.org:5432/billing'))
    expect(after).toHaveTextContent('verify-ca')
    expect(after).toHaveTextContent('Not tested')
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('needs the password again when the host, the port or the user changes, and does not ask the server before', async () => {
    seed()
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await row()).getByTestId('tc-edit-push-1'))
    const d = within(await screen.findByRole('dialog'))
    await user.clear(d.getByLabelText(/^host/i))
    await user.type(d.getByLabelText(/^host/i), 'db2.example.org')
    expect(await d.findByTestId('tc-edit-reenter')).toBeInTheDocument()
    expect(d.getByLabelText(/^password/i)).toHaveAttribute('aria-required', 'true')
    await user.click(d.getByTestId('tc-edit-save'))
    expect(
      await d.findByText(/the password is required when the host, the port or the user changes/i),
    ).toBeInTheDocument()
    expect(sentTo('PUT', /transfer-connections\/4$/)).toHaveLength(0)

    await user.type(d.getByLabelText(/^password/i), 'new-pa55')
    await user.click(d.getByTestId('tc-edit-save'))
    await waitFor(() => expect(sentTo('PUT', /transfer-connections\/4$/)).toHaveLength(1))
    expect(sentTo('PUT', /transfer-connections\/4$/)[0]!.body).toEqual({
      host: 'db2.example.org',
      password: 'new-pa55',
    })
    await waitFor(() =>
      expect(screen.getByTestId('tc-row-push-1')).toHaveTextContent('db2.example.org'),
    )
    expect(document.body.textContent).not.toContain('new-pa55')
    expect(JSON.stringify(getState().liveConnections)).not.toContain('new-pa55')
  })

  it('needs the port and the user to bring the password too, and the pinned root certificate with it', async () => {
    seed('ab'.repeat(32))
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await row()).getByTestId('tc-edit-push-1'))
    const d = within(await screen.findByRole('dialog'))
    await user.clear(d.getByLabelText(/^user/i))
    await user.type(d.getByLabelText(/^user/i), 'other_user')
    await user.type(d.getByLabelText(/^password/i), 'new-pa55')
    await user.click(d.getByTestId('tc-edit-save'))
    expect(await d.findByText(/pinned root certificate is given again/i)).toBeInTheDocument()
    expect(sentTo('PUT', /transfer-connections\/4$/)).toHaveLength(0)
    await user.type(d.getByLabelText(/^root certificate/i), '-----BEGIN CERTIFICATE-----')
    await user.click(d.getByTestId('tc-edit-save'))
    await waitFor(() => expect(sentTo('PUT', /transfer-connections\/4$/)).toHaveLength(1))
    expect(sentTo('PUT', /transfer-connections\/4$/)[0]!.body).toMatchObject({
      userName: 'other_user',
      password: 'new-pa55',
      rootCertificate: '-----BEGIN CERTIFICATE-----',
    })
  })

  it('shows the answer reenter_secret of the server in a notice and at the password', async () => {
    seed()
    mockServer.use(
      http.put('*/api/v1/transfer-connections/:id', () =>
        HttpResponse.json(
          {
            type: 'about:blank',
            title: 'Validation failed',
            status: 422,
            code: 'validation_failed',
            detail: 'The host, the port or the user changed.',
            errors: [
              {
                field: 'password',
                message: 'give the password again: the old login goes nowhere else.',
                code: 'reenter_secret',
              },
            ],
          },
          { status: 422, headers: { 'content-type': 'application/problem+json' } },
        ),
      ),
    )
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await row()).getByTestId('tc-edit-push-1'))
    const d = within(await screen.findByRole('dialog'))
    await user.clear(d.getByLabelText(/^database/i))
    await user.type(d.getByLabelText(/^database/i), 'billing')
    await user.click(d.getByTestId('tc-edit-save'))
    expect(await d.findAllByText(/give the password again/i)).not.toHaveLength(0)
    expect(d.getByLabelText(/^password/i)).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(getState().liveConnections[0]!.databaseName).toBe('app')
  })
})
