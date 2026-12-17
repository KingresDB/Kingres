// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Bugs of the console found in the second review of 0.5 (branch kingres-19-0.5-mcp): the failover dialogs read a failed read of the shard
// groups as "nothing to do", the Security page was closed to kingres_ops although its stored secrets are theirs, and some reads polled at a
// fixed rate through an outage.
import { describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { gated } from '@/api/queries'
import { ApiError } from '@/api/problem'
import { clickRowAction, renderApp } from './helpers'

const failTopology = () =>
  mockServer.use(
    http.get('*/api/v1/replication/topology', () =>
      HttpResponse.json(
        {
          type: 'about:blank',
          title: 'Service unavailable',
          status: 503,
          code: 'service_unavailable',
          detail: 'try later',
        },
        { status: 503, headers: { 'Content-Type': 'application/problem+json' } },
      ),
    ),
  )

describe('the failover dialog when the shard groups cannot be read', () => {
  it('says so and offers nothing to fail over, instead of saying that there is nothing to do', async () => {
    failTopology()
    const user = userEvent.setup()
    await renderApp('/servers')
    const row = await screen.findByTestId('server-row-10.0.0.11')
    await clickRowAction(user, row, /fail ?over/i)
    const dialog = within(await screen.findByRole('dialog', { name: /fail over server/i }))
    expect(await dialog.findByTestId('topology-error', {}, { timeout: 5000 })).toHaveTextContent(
      /could not be read/i,
    )
    expect(dialog.queryByTestId('no-groups')).toBeNull()
    expect(dialog.queryByTestId('failover-groups')).toBeNull()
  })
})

describe('the Security page', () => {
  it('opens for kingres_ops with the one section that role may read', async () => {
    await renderApp('/security', { user: 'ops' })
    const tabs = await screen.findAllByRole('tab')
    expect(tabs.map((t) => t.textContent?.trim())).toEqual(['Stored secrets'])
  })

  it('shows every section to kingres_admin, roles first', async () => {
    await renderApp('/security')
    const tabs = await screen.findAllByRole('tab')
    expect(tabs[0]).toHaveTextContent('Roles')
    expect(tabs.map((t) => t.textContent?.trim())).toEqual(
      expect.arrayContaining(['Roles', 'Access', 'Network access', 'Stored secrets', 'Audit log']),
    )
  })

  it('stays closed to a read-only role', async () => {
    await renderApp('/security', { user: 'viewer' })
    expect(await screen.findByText(/not allowed|forbidden|may not/i)).toBeInTheDocument()
  })
})

describe('polling that depends on the data', () => {
  const problem = (status: number, code: string) =>
    new ApiError({ type: 'about:blank', title: code, status, code, detail: '' } as never)

  it('keeps the interval the data asks for while reads succeed', () => {
    expect(gated({ state: { error: null, status: 'success' } }, 1500)).toBe(1500)
    expect(gated({ state: { error: null, status: 'success' } }, false)).toBe(false)
  })

  it('stops when the server is unreachable and backs off after failures', () => {
    expect(
      gated({ state: { error: problem(409, 'server_unreachable'), status: 'error' } }, 1500),
    ).toBe(false)
    const backedOff = gated(
      {
        state: { error: problem(503, 'service_unavailable'), status: 'error', errorUpdateCount: 3 },
      },
      1500,
    )
    expect(backedOff).toBeGreaterThan(1500)
  })
})
