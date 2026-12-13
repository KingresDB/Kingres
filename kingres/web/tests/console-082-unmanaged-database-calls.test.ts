// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Issue 82: the console must not ask the server for settings of a database it does not manage (the server answers 404 for
// postgres, and the browser logs an error), and the clock line of the Dashboard has a space before the state.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { isAskableDatabase } from '@/lib/databaseNames'
import { renderApp } from './helpers'

/** The database list with `postgres` first, as a cluster has it: not managed (the rest is what the mock answers for `shop`). */
const postgresFirst = http.get('*/api/v1/databases', async ({ request }) => {
  const shop = (await (
    await fetch(new URL('/api/v1/databases/shop', request.url), { headers: request.headers })
  ).json()) as Record<string, unknown>
  return HttpResponse.json({
    items: [{ ...shop, name: 'postgres', managed: false, adoption: null, createdBy: null }, shop],
  })
})

describe('a database the control plane does not manage', () => {
  it('the Workbench does not ask for its approximate aggregates, and starts on a managed database', async () => {
    const asked: string[] = []
    mockServer.use(
      postgresFirst,
      http.get('*/api/v1/databases/:name/approximate-aggregates', ({ params }) => {
        asked.push(String(params.name))
        return HttpResponse.json({ enabled: false, countDistinct: 'exact', servers: [] })
      }),
    )
    await renderApp('/workbench', { user: 'admin' })
    await screen.findByRole('option', { name: 'postgres' })
    await waitFor(() => expect(asked).toContain('shop'))
    expect((screen.getByLabelText('Database') as HTMLSelectElement).value).toBe('shop')
    expect(asked).not.toContain('postgres')
  })

  it('names the system databases the server refuses', () => {
    for (const n of ['postgres', 'template0', 'template1', 'kingres_system', ''])
      expect(isAskableDatabase(n)).toBe(false)
    expect(isAskableDatabase('shop')).toBe(true)
  })
})

describe('the clock line of the Dashboard', () => {
  it('has a space between the server and the state', async () => {
    await renderApp('/dashboard')
    const card = within(await screen.findByTestId('config-card'))
    await waitFor(() => expect(card.getByTestId('cfg-clock')).toHaveTextContent(/\)\s+\S/))
    const text = card.getByTestId('cfg-clock').textContent ?? ''
    expect(text).not.toMatch(/\)(Differs|In sync|Out of sync)/)
    expect(text).toMatch(/\) (Differs|In sync|Out of sync|[A-Z])/)
  })
})
