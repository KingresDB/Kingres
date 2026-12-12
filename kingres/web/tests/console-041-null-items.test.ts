// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C04: the server sent `items: null` for the check reports of a database with a ledger (a Go nil slice); the Ledger page threw
// "Cannot read properties of null (reading 'id')". A list with null items is an empty list.
import { describe, expect, it, vi } from 'vitest'
import { screen } from '@testing-library/vue'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { endpoints } from '@/api/endpoints'
import { renderApp } from './helpers'

describe('a list that comes as items: null', () => {
  it('is read as an empty list', async () => {
    mockServer.use(
      http.get('*/api/v1/databases/:name/ledger/check-reports', () =>
        HttpResponse.json({ items: null, nextCursor: null }),
      ),
    )
    const page = await endpoints.listLedgerCheckReports('shop', {})
    expect(page.items).toEqual([])
  })

  it('does not break the Overview of the Ledger page', async () => {
    const errors = vi.spyOn(console, 'error').mockImplementation(() => {})
    mockServer.use(
      http.get('*/api/v1/databases/:name/ledger/check-reports', () =>
        HttpResponse.json({ items: null, nextCursor: null }),
      ),
      http.get('*/api/v1/databases/:name/ledger/verifications', () =>
        HttpResponse.json({ items: null, nextCursor: null }),
      ),
    )
    await renderApp('/ledger')
    await screen.findByTestId('check-reports')
    await new Promise((r) => setTimeout(r, 300))
    const text = errors.mock.calls.map((c) => c.map(String).join(' ')).join('\n')
    expect(text).not.toMatch(/reading 'id'/)
    expect(screen.getByTestId('check-reports')).toBeInTheDocument()
    errors.mockRestore()
  })
})
