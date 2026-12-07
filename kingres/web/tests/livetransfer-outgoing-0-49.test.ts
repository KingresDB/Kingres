// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The outgoing transfers in the console (contract 0.49.0, phase 24): nothing is shown while the switch is off, a push is started only after
// the administrator confirmed that the target is trusted, a refusal of the preflight is said in words, and an abandon asks first and can
// also drop the tables that the transfer made.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { liveSwitches } from '@/mocks/livetransfer'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

const bodies: { path: string; body: Record<string, unknown> }[] = []
mockServer.events.on('request:start', async ({ request }) => {
  const path = new URL(request.url).pathname
  if (request.method === 'POST' && path.includes('/live-transfers'))
    bodies.push({ path, body: (await request.clone().json()) as Record<string, unknown> })
})
beforeEach(() => {
  bodies.length = 0
  liveSwitches.blocked = false
  liveSwitches.superuser = true
})

function seed() {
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
    rootCertificateDigest: null,
    createdBy: 'alice',
    createdAt: '2026-12-03T09:00:00Z',
    lastTest: null,
  })
  s.nextLiveConnection = 5
}
const panel = async () => within(await screen.findByTestId('outgoing-transfers'))

async function openStart(user: ReturnType<typeof userEvent.setup>) {
  await user.click((await panel()).getByTestId('ot-start'))
  const d = within(await screen.findByRole('dialog'))
  await user.type(d.getByLabelText(/^database/i), 'shop')
  await user.selectOptions(d.getByLabelText(/^target/i), 'push-1')
  return d
}

describe('the outgoing transfers in the console', () => {
  it('is not on the page while the switch is off', async () => {
    await renderApp('/settings')
    await screen.findByTestId('live-transfer-settings')
    expect(screen.queryByTestId('outgoing-transfers')).not.toBeInTheDocument()
  })

  it('starts a push only after the target is confirmed as trusted, and names the acknowledgement', async () => {
    seed()
    const user = userEvent.setup()
    await renderApp('/settings')
    const d = await openStart(user)
    await user.click(d.getByTestId('ot-save'))
    expect(await d.findByRole('alert')).toHaveTextContent('Confirm that the target is trusted.')
    expect(bodies).toHaveLength(0)
    await user.click(d.getByTestId('ot-trusted'))
    await user.click(d.getByTestId('ot-save'))
    const row = await screen.findByTestId('ot-row-1')
    expect(row).toHaveTextContent('shop')
    expect(row).toHaveTextContent('push-1')
    expect(screen.getByTestId('ot-state-1')).toHaveTextContent('preparing')
    expect(bodies).toHaveLength(1)
    expect(bodies[0]!.body).toEqual({
      databaseName: 'shop',
      mode: 'push',
      connectionId: 4,
      acknowledge: ['trusted_target'],
    })
  })

  it('says that the preflight refused, and keeps the form', async () => {
    seed()
    liveSwitches.blocked = true
    const user = userEvent.setup()
    await renderApp('/settings')
    const d = await openStart(user)
    await user.click(d.getByTestId('ot-trusted'))
    await user.click(d.getByTestId('ot-save'))
    expect(await screen.findByText(/the transfer cannot start/i)).toBeInTheDocument()
    expect(getState().liveTransfers).toHaveLength(0)
    expect(within(screen.getByRole('dialog')).getByLabelText(/^database/i)).toHaveValue('shop')
  })

  it('asks for the log acknowledgement of a login that is not a superuser, and sends it only when it is ticked', async () => {
    seed()
    liveSwitches.superuser = false
    const user = userEvent.setup()
    await renderApp('/settings')
    const d = await openStart(user)
    await user.click(d.getByTestId('ot-trusted'))
    await user.click(d.getByTestId('ot-save'))
    expect(await screen.findByText(/the transfer cannot start/i)).toBeInTheDocument()
    expect(bodies.at(-1)!.body.acknowledge).toEqual(['trusted_target'])
    expect(getState().liveTransfers).toHaveLength(0)
    await user.click(d.getByTestId('ot-maylog'))
    await user.click(d.getByTestId('ot-save'))
    await screen.findByTestId('ot-row-1')
    expect(bodies.at(-1)!.body.acknowledge).toEqual(['trusted_target', 'target_may_log_password'])
    expect(getState().liveTransfers).toHaveLength(1)
  })

  it('abandons after a confirmation and can drop the tables of the target', async () => {
    seed()
    const now = '2026-12-03T09:00:00Z'
    getState().liveTransfers.push({
      transferId: 1,
      direction: 'out',
      mode: 'push',
      databaseName: 'shop',
      connectionId: 4,
      state: 'copying',
      stateDetail: null,
      createdBy: 'alice',
      createdAt: now,
      updatedAt: now,
      expiresAt: null,
    })
    getState().nextLiveTransfer = 2
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('ot-abandon-1'))
    const d = within(await screen.findByRole('dialog'))
    expect(d.getByText(/the tables on the target are kept/i)).toBeInTheDocument()
    await user.click(d.getByTestId('ot-remove-tables'))
    await user.click(d.getByRole('button', { name: /abandon transfer/i }))
    await waitFor(() => expect(screen.getByTestId('ot-state-1')).toHaveTextContent('abandoning'))
    expect(bodies.at(-1)).toEqual({
      path: '/api/v1/live-transfers/1/abandon',
      body: { removeTargetTables: true },
    })
    // a transfer that is being abandoned cannot be abandoned again
    expect(screen.getByTestId('ot-abandon-1')).toHaveAttribute('aria-disabled', 'true')
  })
})
