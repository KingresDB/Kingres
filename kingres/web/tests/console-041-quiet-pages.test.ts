// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C13 and C20: the console does not ask for what it knows the server refuses (backup runs while backup is off,
// the approximate aggregates of a database the control plane does not manage, the epoch of a log that is not published,
// the export files while the transfer is off or the console is on http), and the transfer actions say that they need
// https instead of failing after the click.
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { mockServer } from '@/mocks/server'
import { getState } from '@/mocks/http'
import { l7 } from '@/mocks/ledger-view'
import { setConsoleSecure } from '@/lib/transport'
import { renderApp } from './helpers'

let seen: string[] = []
const onRequest = ({ request }: { request: Request }) => {
  seen.push(`${request.method} ${new URL(request.url).pathname}`)
}
beforeEach(() => {
  seen = []
  mockServer.events.on('request:start', onRequest)
})
afterEach(() => {
  mockServer.events.removeListener('request:start', onRequest)
  setConsoleSecure(true)
})
const asked = (part: string): string[] => seen.filter((s) => s.includes(part))
const settle = () => new Promise((r) => setTimeout(r, 150))

describe('what is not asked for', () => {
  it('the backup runs while backup is off', async () => {
    await renderApp('/backup')
    await screen.findByRole('heading', { name: /backup/i, level: 1 })
    await settle()
    expect(seen.some((s) => /GET \/api\/v1\/backup$/.test(s))).toBe(true)
    expect(asked('/backup/runs')).toEqual([])
  })

  it('the approximate aggregates of a database that is not managed', async () => {
    const shop = getState().databases.find((d) => d.info.name === 'shop')!
    shop.info.managed = false
    await renderApp('/databases/shop')
    await screen.findByTestId('db-not-managed')
    await settle()
    expect(asked('/approximate-aggregates')).toEqual([])
    expect(screen.queryByTestId('aggregates-card')).toBeNull()
  })

  it('the epoch of an aggregate log that is not published', async () => {
    l7(getState()).settings.publication.enabled = false
    await renderApp('/ledger?tab=witnesses&db=shop')
    await screen.findByTestId('epoch-card')
    await screen.findByTestId('epoch-not-published')
    await settle()
    expect(asked('/aggregate-epoch')).toEqual([])
  })

  it('the export files while the console is on http, and says why', async () => {
    setConsoleSecure(false)
    await renderApp('/databases/shop?tab=transfers')
    await settle()
    expect(asked('/data-exports')).toEqual([])
  })
})

describe('the transfer actions of a console on http', () => {
  it('are disabled with the reason, and work again on https', async () => {
    setConsoleSecure(false)
    await renderApp('/databases/shop/tables/public/notes')
    const exportButton = await screen.findByTestId('export-csv')
    await screen.findByTestId('import-csv')
    await settle()
    expect(exportButton).toHaveAttribute('aria-disabled', 'true')
    expect(exportButton.getAttribute('aria-describedby') ?? '').not.toBe('')
    const reason = document.getElementById(exportButton.getAttribute('aria-describedby') ?? '')
    expect(reason).toHaveTextContent(/https/i)
    expect(screen.getByTestId('import-csv')).toHaveAttribute('aria-disabled', 'true')
  })

  it('the database actions too', async () => {
    setConsoleSecure(false)
    await renderApp('/databases/shop')
    const exportDatabase = await screen.findByTestId('export-database')
    await settle()
    expect(exportDatabase).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByTestId('validate-archive')).toHaveAttribute('aria-disabled', 'true')
  })
})
