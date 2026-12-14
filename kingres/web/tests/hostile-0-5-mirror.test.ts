// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Names and texts that come from a foreign source database (the catalog of a source, the report of an incoming transfer,
// the tables of a sharded database) are drawn through SafeName: a right-to-left override or a zero-width character is shown
// as a U+ code and never reorders what is around it.
import { afterEach, describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { hostileReport } from '@/mocks/livetransfer'
import TableSetupGuide from '@/components/TableSetupGuide.vue'
import type { Table } from '@/api/types'
import { renderApp, renderComponent } from './helpers'

const RLO = String.fromCodePoint(0x202e)
const ZW = String.fromCodePoint(0x200b)

afterEach(() => {
  hostileReport.on = false
})

describe('text from a source or a database is made visible', () => {
  it('the table guide shows hidden characters of the database and the table', async () => {
    const tables = [
      { schema: `pub${ZW}`, name: `${RLO}ders`, classes: ['plain'] },
    ] as unknown as Table[]
    await renderComponent(TableSetupGuide, { databaseName: `${RLO}shop`, tables })
    const button = await screen.findByTestId('guide-distribute')
    expect(button.textContent).not.toContain(RLO)
    expect(button.textContent).not.toContain(ZW)
    expect(button.textContent).toContain('U+202E')
    expect(button.textContent).toContain('U+200B')
  })

  it('the report of an incoming transfer shows hidden characters next to the acknowledge box', async () => {
    const s = getState()
    s.settings.liveTransfer!.enabled = true
    s.liveConnections.push({
      connectionId: 7,
      name: `old${ZW}-pg`,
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
    hostileReport.on = true
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('it-start'))
    const d = within(await screen.findByRole('dialog'))
    await user.type(d.getByLabelText(/^new database/i), 'shop')
    const select = d.getByLabelText(/^source \*/i)
    const option = within(select).getByRole('option', { name: /old/ })
    expect(option.textContent).not.toContain(ZW)
    await user.selectOptions(select, option)
    await user.click(d.getByTestId('it-read'))
    const items = await d.findByTestId('it-items')
    expect(items.textContent).not.toContain(RLO)
    expect(items.textContent).toContain('U+202E')
  })
})
