// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The connections to other servers in the console (contract 0.52.0, phase 24): nothing is shown while the switch is off, a connection is
// added with the password typed once and never shown again, the refusals of the server are said in words, a test shows its code and not a
// text of the other server, and a connection is deleted after a confirmation.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { liveSwitches, liveTest } from '@/mocks/livetransfer'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

const bodies: Record<string, unknown>[] = []
mockServer.events.on('request:start', async ({ request }) => {
  if (request.method === 'POST' && new URL(request.url).pathname.endsWith('/transfer-connections'))
    bodies.push((await request.clone().json()) as Record<string, unknown>)
})
beforeEach(() => {
  bodies.length = 0
  liveSwitches.sealed = true
  liveSwitches.active = 0
  liveTest.code = 'ok'
})

const on = () => {
  getState().settings.liveTransfer!.enabled = true
}
const panel = async () => within(await screen.findByTestId('transfer-connections'))

async function fill(user: ReturnType<typeof userEvent.setup>, host = 'db.example.org') {
  const d = within(await screen.findByRole('dialog'))
  await user.type(d.getByLabelText(/^name/i), 'push-1')
  await user.selectOptions(d.getByLabelText(/purpose/i), 'target')
  await user.type(d.getByLabelText(/^host/i), host)
  await user.clear(d.getByLabelText(/^port/i))
  await user.type(d.getByLabelText(/^port/i), '5432')
  await user.type(d.getByLabelText(/^database/i), 'app')
  await user.type(d.getByLabelText(/^user/i), 'kingres_push')
  await user.type(d.getByLabelText(/^password/i), 'pa55-word')
  return d
}

describe('the connections to other servers in the console', () => {
  it('is not on the page while the switch is off', async () => {
    await renderApp('/settings')
    await screen.findByTestId('live-transfer-settings')
    expect(screen.queryByTestId('transfer-connections')).not.toBeInTheDocument()
  })

  it('adds a connection: the password goes once, the list says only that one is held', async () => {
    on()
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await panel()).getByTestId('tc-add'))
    const d = await fill(user)
    expect(d.getByLabelText(/^password/i)).toHaveAttribute('type', 'password')
    await user.click(d.getByTestId('tc-save'))
    const row = await screen.findByTestId('tc-row-push-1')
    expect(row).toHaveTextContent('kingres_push@db.example.org:5432/app')
    expect(row).toHaveTextContent('verify-full')
    expect(bodies).toHaveLength(1)
    expect(bodies[0]).toMatchObject({
      name: 'push-1',
      purpose: 'target',
      port: 5432,
      sslmode: 'verify-full',
      password: 'pa55-word',
    })
    expect(document.body.textContent).not.toContain('pa55-word')
    expect(JSON.stringify(getState().liveConnections)).not.toContain('pa55')
  })

  it('says why a connection was refused: an address of the cluster itself, and a server that cannot open the key of the store', async () => {
    on()
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await panel()).getByTestId('tc-add'))
    let d = await fill(user, '127.0.0.1')
    await user.click(d.getByTestId('tc-save'))
    expect(await screen.findByText(/the address is refused/i)).toBeInTheDocument()
    expect(getState().liveConnections).toHaveLength(0)
    await user.clear(d.getByLabelText(/^host/i))
    await user.type(d.getByLabelText(/^host/i), 'db.example.org')
    liveSwitches.sealed = false
    await user.click(d.getByTestId('tc-save'))
    expect(await screen.findByText(/a server cannot seal a secret/i)).toBeInTheDocument()
    d = within(screen.getByRole('dialog'))
    expect(d.getByLabelText(/^password/i)).toHaveValue('pa55-word') // the form is kept for another try
    expect(getState().liveConnections).toHaveLength(0)
  })

  it('does not ask the server for what is wrong in the form', async () => {
    on()
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await panel()).getByTestId('tc-add'))
    const d = within(await screen.findByRole('dialog'))
    await user.click(d.getByTestId('tc-save'))
    expect(await d.findByText(/use lower-case letters/i)).toBeInTheDocument()
    expect(d.getByText(/the password is required/i)).toBeInTheDocument()
    expect(bodies).toHaveLength(0)
  })

  it('shows the code of a test and what it means, never a text of the other server', async () => {
    on()
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await panel()).getByTestId('tc-add'))
    const d = await fill(user)
    await user.click(d.getByTestId('tc-save'))
    await screen.findByTestId('tc-row-push-1')
    expect(await screen.findByText('Not tested')).toBeInTheDocument()
    liveTest.code = 'tls_failed'
    await user.click(screen.getByTestId('tc-test-push-1'))
    expect(await screen.findByTestId('tc-code-push-1')).toHaveTextContent('tls_failed')
    expect(screen.getByTestId('tc-row-push-1')).toHaveTextContent(/certificate does not chain/i)
    liveTest.code = 'ok'
    await user.click(screen.getByTestId('tc-test-push-1'))
    await waitFor(() => expect(screen.getByTestId('tc-code-push-1')).toHaveTextContent('ok'))
  })

  it('drops the typed password when the dialog is closed, and a second dialog starts empty', async () => {
    on()
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await panel()).getByTestId('tc-add'))
    const d = await fill(user)
    await user.click(d.getByRole('button', { name: /cancel/i }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    await user.click((await panel()).getByTestId('tc-add'))
    const again = within(await screen.findByRole('dialog'))
    expect(again.getByLabelText(/^password/i)).toHaveValue('')
  })

  it('deletes after a confirmation', async () => {
    on()
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click((await panel()).getByTestId('tc-add'))
    const d = await fill(user)
    await user.click(d.getByTestId('tc-save'))
    const row = within(await screen.findByTestId('tc-row-push-1'))
    await user.click(row.getByRole('button', { name: /delete/i }))
    const dlg = within(await screen.findByRole('dialog'))
    expect(getState().liveConnections).toHaveLength(1)
    await user.click(dlg.getByRole('button', { name: /delete connection/i }))
    await waitFor(() => expect(getState().liveConnections).toHaveLength(0))
  })
})
