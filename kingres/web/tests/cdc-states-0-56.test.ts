// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Mirrors in the console (contract 0.55.0, phase 25): the three states of the page of its own (off, empty, error), the entry in the
// navigation, the settings block with its switch, the role gating (kingres_ops reads, kingres_admin acts), and that no secret of a source is
// ever shown.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { cdcSwitches } from '@/mocks/cdc-data'
import { seedMirror } from '@/mocks/cdc'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

beforeEach(() => {
  cdcSwitches.sealed = true
})

describe('the page Mirrors: its three states', () => {
  it('is Off while the switch is off: says what a mirror is, that turning on starts nothing, and offers the switch to an administrator', async () => {
    const user = userEvent.setup()
    await renderApp('/mirrors')
    const off = within(await screen.findByTestId('mirrors-off'))
    expect(off.getByText(/mirroring is off/i)).toBeInTheDocument()
    expect(off.getByText(/turning it on installs and starts nothing/i)).toBeInTheDocument()
    expect(off.getByText(/optional package kingres-cdc on every server/i)).toBeInTheDocument()
    expect(screen.queryByTestId('mirrors-list')).toBeNull()
    await user.click(off.getByTestId('mirrors-turn-on'))
    expect(await screen.findByTestId('mirrors-list')).toBeInTheDocument()
    expect(getState().settings.cdc?.enabled).toBe(true)
  })

  it('says why the switch was refused, and stays off', async () => {
    cdcSwitches.sealed = false
    const user = userEvent.setup()
    await renderApp('/mirrors')
    await user.click(await screen.findByTestId('mirrors-turn-on'))
    expect(await screen.findByText(/readable key of the credential store/i)).toBeInTheDocument()
    expect(getState().settings.cdc?.enabled).toBe(false)
  })

  it('is Empty when there is no mirror: the set-up button and the six kinds with their versions', async () => {
    getState().settings.cdc!.enabled = true
    await renderApp('/mirrors')
    const empty = within(await screen.findByTestId('mirrors-empty'))
    for (const k of ['PostgreSQL', 'MySQL', 'MariaDB', 'SQL Server', 'Oracle', 'DB2'])
      expect(empty.getByText(new RegExp(`^${k}`))).toBeInTheDocument()
    expect(screen.getByTestId('mirrors-setup')).toBeInTheDocument()
  })

  it('is in Error when the setting cannot be read: "nothing was started"', async () => {
    mockServer.use(
      http.get('*/api/v1/settings/cluster', () =>
        HttpResponse.json(
          { type: 'x', title: 'x', status: 503, code: 'service_unavailable', requestId: 'r' },
          { status: 503, headers: { 'Content-Type': 'application/problem+json' } },
        ),
      ),
    )
    await renderApp('/mirrors')
    const err = within(await screen.findByTestId('mirrors-error'))
    expect(err.getByText(/cannot be read; nothing was started/i)).toBeInTheDocument()
  })

  it('is in Error on a cluster formed by the chart or the operator: the reason and no button', async () => {
    getState().settings.cdc!.enabled = true
    mockServer.use(
      http.get('*/api/v1/cdc/mirrors', () =>
        HttpResponse.json(
          {
            type: 'x',
            title: 'x',
            status: 422,
            code: 'not_available_in_container',
            requestId: 'r',
          },
          { status: 422, headers: { 'Content-Type': 'application/problem+json' } },
        ),
      ),
    )
    await renderApp('/mirrors')
    expect(await screen.findByTestId('mirrors-in-container')).toHaveTextContent(
      /not available on a cluster formed by the chart or the operator/i,
    )
    expect(screen.queryByTestId('mirrors-setup')).toBeNull()
  })

  it('names a server that lacks the package, with the step that fixes it', async () => {
    seedMirror(getState())
    cdcSwitches.packageMissing = true
    await renderApp('/mirrors')
    expect(await screen.findAllByTestId('cdc-package-missing')).not.toHaveLength(0)
    expect((await screen.findAllByText(/install the package kingres-cdc/i)).length).toBeGreaterThan(
      0,
    )
  })
})

describe('the entry in the navigation and the settings block', () => {
  it('lists Mirrors for kingres_ops and not for kingres_readonly', async () => {
    await renderApp('/dashboard', { user: 'ops' })
    expect(await screen.findByRole('link', { name: 'Mirrors' })).toBeInTheDocument()
  })

  it('does not list Mirrors for a read-only account and sends it away from the page', async () => {
    const h = await renderApp('/mirrors', { user: 'viewer' })
    await waitFor(() => expect(h.router.currentRoute.value.name).toBe('forbidden'))
    expect(screen.queryByRole('link', { name: 'Mirrors' })).toBeNull()
  })

  it('shows the cdc settings block, off by default, and switches it on sending only the group cdc', async () => {
    const bodies: unknown[] = []
    mockServer.events.on('request:start', async ({ request }) => {
      if (request.method === 'PATCH' && new URL(request.url).pathname.endsWith('/settings/cluster'))
        bodies.push(await request.clone().json())
    })
    const user = userEvent.setup()
    await renderApp('/settings')
    const block = within(await screen.findByTestId('cdc-settings'))
    expect(block.getByTestId('cdc-state')).toHaveTextContent(/off\. nothing of mirroring runs/i)
    await user.click(block.getByTestId('cdc-enabled'))
    await user.click(block.getByTestId('cdc-save'))
    expect(await block.findByTestId('cdc-saved')).toBeInTheDocument()
    expect(bodies).toEqual([{ cdc: { enabled: true } }])
    expect(getState().settings.cdc?.enabled).toBe(true)
  })

  it('refuses a value out of range before it asks the server', async () => {
    const user = userEvent.setup()
    await renderApp('/settings')
    const block = within(await screen.findByTestId('cdc-settings'))
    const max = block.getByLabelText(/mirrors at once/i)
    await user.clear(max)
    await user.type(max, '99')
    await user.click(block.getByTestId('cdc-save'))
    expect(await block.findByText(/must be a whole number between 1 and 16/i)).toBeInTheDocument()
  })
})

describe('roles and secrets', () => {
  it('lets kingres_ops read the mirrors but not act: the buttons say which role they need', async () => {
    seedMirror(getState())
    await renderApp('/mirrors', { user: 'ops' })
    const list = within(await screen.findByTestId('mirrors-list'))
    expect(await list.findByText('shop-copy')).toBeInTheDocument()
    const setup = screen.getByTestId('mirrors-setup')
    expect(setup).toHaveAttribute('aria-disabled', 'true')
    expect(setup).toHaveTextContent(/requires the kingres_admin cluster role/i)
  })

  it('never shows a secret of a source: the password field is write-only and the list says only that one is kept', async () => {
    const user = userEvent.setup()
    seedMirror(getState())
    await renderApp('/mirrors')
    const sources = within(await screen.findByTestId('cdc-sources'))
    expect(await sources.findByText(/kept \(not shown\)/i)).toBeInTheDocument()
    await user.click(sources.getByTestId('cs-add'))
    const dialog = within(await screen.findByRole('dialog'))
    const pw = dialog.getByTestId('src-password')
    expect(pw).toHaveAttribute('type', 'password')
    await user.type(dialog.getByTestId('src-name'), 'orders-db')
    await user.type(dialog.getByTestId('src-host'), 'orders.example.org')
    await user.type(dialog.getByTestId('src-db'), 'orders')
    await user.type(dialog.getByTestId('src-user'), 'mirror')
    await user.type(pw, 's3cret-pass')
    await user.click(dialog.getByTestId('src-save'))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(await sources.findByText('orders-db')).toBeInTheDocument()
    expect(document.body.textContent).not.toContain('s3cret-pass')
    const stored = getState()
    expect(JSON.stringify(stored.settings)).not.toContain('s3cret-pass')
  })
})
