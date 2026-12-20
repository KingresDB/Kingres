// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Fixes of 0.5.5 (console bugs found on the 0.5.4 build).
import { describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { seedMirror } from '@/mocks/cdc'
import { warmupOf } from '@/mocks/warmup'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'
import stepperSource from '@/components/Stepper.vue?raw'

describe('B1: the Servers card of Mirrors', () => {
  it('lists a server whose drivers are null instead of throwing', async () => {
    seedMirror(getState())
    mockServer.use(
      http.get('*/api/v1/cdc/servers', () =>
        HttpResponse.json({
          items: [
            {
              serverId: 'srv-1',
              packageVersion: '0.5.4',
              runtime: null,
              drivers: null,
              socket: null,
              runners: [],
              freeMemoryBytes: null,
            },
          ],
        }),
      ),
    )
    await renderApp('/mirrors')
    const card = within(await screen.findByTestId('cdc-servers'))
    expect(await card.findByText('srv-1')).toBeInTheDocument()
    expect(card.getByText('none')).toBeInTheDocument()
  })
})

describe('B2: Warm-up > Databases lists the databases that have no record yet', () => {
  it('lists every database of the cluster and switches one on', async () => {
    const w = warmupOf(getState())
    w.settings.enabled = true
    w.settings.manual.enabled = true
    w.databases = []
    const names = getState().databases.map((d) => d.info.name)
    expect(names.length).toBeGreaterThan(0)
    const user = userEvent.setup()
    await renderApp('/warmup?tab=databases')
    const table = within(await screen.findByTestId('databases-table', {}, { timeout: 30_000 }))
    for (const n of names) expect(table.getByText(n)).toBeInTheDocument()
    expect(screen.queryByText(/No database is listed/)).toBeNull()
    await user.click(table.getByTestId(`db-${names[0]}`))
    const d = within(await screen.findByRole('dialog', { name: /Switch Warm-up on for/ }))
    await user.click(d.getByRole('button', { name: 'Switch on' }))
    await waitFor(() => expect(w.databases.some((x) => x.database === names[0])).toBe(true))
  })
})

describe('B4 and B5: the incoming transfer dialog', () => {
  async function openAndRead(user: ReturnType<typeof userEvent.setup>) {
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
    await renderApp('/settings')
    await user.click(await screen.findByTestId('it-start'))
    const d = within(await screen.findByRole('dialog'))
    await user.type(d.getByLabelText(/^new database/i), 'shop')
    await user.selectOptions(d.getByLabelText(/^source \*/i), 'old-pg')
    await user.click(d.getByTestId('it-read'))
    await d.findByTestId('it-tables')
    await user.click(d.getByTestId('it-ack-insert_only:public.audit_log'))
    return d
  }

  it('is a wide dialog whose table keeps the name column in view (B4)', async () => {
    const d = await openAndRead(userEvent.setup())
    expect(screen.getByRole('dialog')).toHaveClass('wide')
    expect(d.getByTestId('it-tables')).toHaveClass('it-tables')
  })

  it('refuses a distribution column that is not part of the key before the start (B5)', async () => {
    const user = userEvent.setup()
    const d = await openAndRead(user)
    expect(d.getByTestId('it-save')).toBeEnabled()
    const col = d.getByLabelText('Distribution column of public.order_lines')
    await user.clear(col)
    await user.type(col, 'quantity')
    expect(await d.findByTestId('it-column-error-public.order_lines')).toHaveTextContent(
      /part of the primary key \(order_id, line_no\)/,
    )
    expect(d.getByTestId('it-save')).toBeDisabled()
    await user.clear(col)
    await user.type(col, 'line_no')
    await waitFor(() => expect(d.queryByTestId('it-column-error-public.order_lines')).toBeNull())
    expect(d.getByTestId('it-save')).toBeEnabled()
  })
})

describe('B7: no request that the contract answers with 404 for a thing that is simply not there', () => {
  const seen: string[] = []
  mockServer.events.on('request:start', ({ request }) => {
    seen.push(`${request.method} ${new URL(request.url).pathname}`)
  })

  it('a table page reads the policies of its database, never the policy of one table', async () => {
    const w = warmupOf(getState())
    w.settings.enabled = true
    w.settings.keeper.enabled = true
    seen.length = 0
    await renderApp('/databases/shop/tables/public/notes')
    expect(
      await screen.findByTestId('warmup-table-none', {}, { timeout: 30_000 }),
    ).toBeInTheDocument()
    expect(seen.some((r) => /\/warm-policy$/.test(r))).toBe(false)
    expect(seen.some((r) => r === 'GET /api/v1/warmup/tables')).toBe(true)
  })

  it('the cutover page of a mirror that is not planned asks once and does not poll', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      const { mirrorId } = seedMirror(getState())
      seen.length = 0
      await renderApp(`/mirrors/${mirrorId}/cutover`)
      await screen.findByTestId('cutover-plan', {}, { timeout: 30_000 })
      const asked = () => seen.filter((r) => r.endsWith('/cutover')).length
      expect(asked()).toBe(1)
      await vi.advanceTimersByTimeAsync(30_000)
      expect(asked()).toBe(1)
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('B10: a step of the stepper never wraps its title', () => {
  // jsdom lays nothing out, so the rule itself is checked: a step is one unit that moves to the next row whole.
  it('keeps the title of a step on one line', () => {
    const rule = /\.step \{([^}]*)\}/.exec(stepperSource)?.[1] ?? ''
    expect(rule).toMatch(/white-space:\s*nowrap/)
    expect(rule).toMatch(/flex:\s*0 0 auto/)
  })
})
