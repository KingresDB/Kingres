// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Fixes of 0.5.5 (console bugs found on the 0.5.4 build).
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { seedMirror } from '@/mocks/cdc'
import { warmupOf } from '@/mocks/warmup'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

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
