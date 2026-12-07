// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The settings of the live transfer of a database in the console (contract 0.49.0, phase 24): off by default and said so, the switch
// and the limits sent as the group `liveTransfer` and nothing else, the refusals of the server shown in words, and the contract's
// own list of problem codes explained.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { liveSwitches } from '@/mocks/livetransfer'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

const bodies: unknown[] = []
mockServer.events.on('request:start', async ({ request }) => {
  const url = new URL(request.url)
  if (request.method === 'PATCH' && url.pathname.endsWith('/settings/cluster'))
    bodies.push(await request.clone().json())
})
beforeEach(() => {
  bodies.length = 0
  liveSwitches.sealed = true
  liveSwitches.active = 0
})

const block = async () => within(await screen.findByTestId('live-transfer-settings'))
const save = (b: ReturnType<typeof within>) =>
  b.getByRole('button', { name: /save live transfer settings/i })

describe('the live transfer settings in the console', () => {
  it('says off by default, with what off means', async () => {
    await renderApp('/settings')
    const b = await block()
    expect(b.getByTestId('live-transfer-enabled')).not.toBeChecked()
    expect(b.getByTestId('live-transfer-state')).toHaveTextContent(
      /off\. nothing of the live transfer runs.*passphrase file on every server/i,
    )
    expect(getState().settings.liveTransfer?.enabled).toBe(false)
  })

  it('switches on and sends only the group liveTransfer with the one thing that changed', async () => {
    const user = userEvent.setup()
    await renderApp('/settings')
    const b = await block()
    await user.click(b.getByTestId('live-transfer-enabled'))
    await user.click(save(b))
    expect(await b.findByTestId('live-transfer-saved')).toBeInTheDocument()
    expect(bodies).toEqual([{ liveTransfer: { enabled: true } }])
    expect(getState().settings.liveTransfer?.enabled).toBe(true)
  })

  it('sends a limit in the unit of the contract (GiB become bytes) and refuses a value out of range before it asks the server', async () => {
    const user = userEvent.setup()
    await renderApp('/settings')
    const b = await block()
    const wal = b.getByLabelText(/WAL one slot may hold back/i)
    await user.clear(wal)
    await user.type(wal, '2')
    const max = b.getByLabelText(/transfers at once/i)
    await user.clear(max)
    await user.type(max, '9')
    await user.click(save(b))
    expect(await b.findByText(/must be a whole number between 1 and 8/i)).toBeInTheDocument()
    expect(bodies).toEqual([])
    await user.clear(max)
    await user.type(max, '3')
    await user.click(save(b))
    expect(await b.findByTestId('live-transfer-saved')).toBeInTheDocument()
    expect(bodies).toEqual([{ liveTransfer: { maxActive: 3, maxRetainedWalBytes: 2 * 1024 ** 3 } }])
  })

  it('says in words why the server refused the switch, and keeps the form', async () => {
    liveSwitches.sealed = false
    const user = userEvent.setup()
    await renderApp('/settings')
    const b = await block()
    await user.click(b.getByTestId('live-transfer-enabled'))
    await user.click(save(b))
    expect(await b.findByText(/a server cannot seal a secret/i)).toBeInTheDocument()
    expect(b.getByTestId('live-transfer-enabled')).toBeChecked()
    expect(getState().settings.liveTransfer?.enabled).toBe(false)
  })

  it('refuses to switch off while a transfer is active', async () => {
    getState().settings.liveTransfer!.enabled = true
    liveSwitches.active = 1
    const user = userEvent.setup()
    await renderApp('/settings')
    const b = await block()
    await user.click(b.getByTestId('live-transfer-enabled'))
    await user.click(save(b))
    expect(await b.findByText(/a transfer is in progress/i)).toBeInTheDocument()
    await waitFor(() => expect(getState().settings.liveTransfer?.enabled).toBe(true))
  })
})
